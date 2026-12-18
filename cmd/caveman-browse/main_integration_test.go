//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JuliusBrussee/caveman-browse"
)

const directHelperArgsEnv = "CAVEMAN_BROWSE_DIRECT_HELPER_ARGS"

// The CLI detaches Chrome, so even the process that requested shutdown
// cannot wait for it. Run the real browser through a test-only parent that
// observes process exit, including when the launching CLI has already exited.
const (
	realChromeEnv  = "CAVEMAN_BROWSE_TEST_REAL_CHROME"
	chromeExitFile = "chrome.exited"
)

func TestMain(m *testing.M) {
	chrome := os.Getenv(realChromeEnv)
	if chrome == "" || os.Getenv("CAVEMAN_BROWSE_CHROME") != os.Args[0] {
		os.Exit(m.Run())
	}
	cmd := exec.Command(chrome, os.Args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CAVEMAN_HOME"), chromeExitFile), nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func monitorChrome(t *testing.T) {
	t.Helper()
	t.Setenv(realChromeEnv, os.Getenv("CAVEMAN_BROWSE_CHROME"))
	t.Setenv("CAVEMAN_BROWSE_CHROME", os.Args[0])
}

func directTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	// CDP can disconnect while Chrome is still writing its profile. Register
	// before browser shutdown cleanup so this runs after it and before TempDir.
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, err := os.Stat(filepath.Join(home, chromeExitFile))
			if err == nil {
				return
			}
			if !os.IsNotExist(err) || time.Now().After(deadline) {
				t.Fatalf("waiting for Chrome to exit cleanly before profile removal: %v", err)
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
	return home
}

func TestDirectCLIHelper(t *testing.T) {
	raw := os.Getenv(directHelperArgsEnv)
	if raw == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	monitorChrome(t)
	runDirect(slog.New(slog.NewTextHandler(os.Stderr, nil)), args)
	os.Exit(0)
}

func TestDirectCommandsPersistChromeAcrossProcesses(t *testing.T) {
	chrome := os.Getenv("CAVEMAN_BROWSE_CHROME")
	if chrome == "" {
		t.Skip("CAVEMAN_BROWSE_CHROME is required")
	}
	port := freePort(t)
	home := directTestHome(t)
	baseEnv := append(os.Environ(),
		"CAVEMAN_HOME="+home,
		"CAVEMAN_BROWSE_CHROME="+chrome,
		"CAVEMAN_BROWSE_PORT="+strconv.Itoa(port),
	)
	closed := false
	t.Cleanup(func() {
		if !closed {
			_, _ = runDirectHelper(baseEnv, []string{"close"})
		}
	})

	html := `<main><h1>Browse Proof</h1><button onclick="document.querySelector('h1').textContent='Saved'">Save</button></main>`
	pageURL := "data:text/html," + url.PathEscape(html)
	snapshot, err := runDirectHelper(baseEnv, []string{"snapshot", pageURL, "Save"})
	if err != nil {
		t.Fatalf("snapshot subprocess: %v\n%s", err, snapshot)
	}
	accounting := snapshotAccounting(t, snapshot)
	uid := compactUID(snapshot, "Save")
	before, beforeErr := strconv.Atoi(accounting["before"])
	after, afterErr := strconv.Atoi(accounting["after"])
	if uid == "" || !strings.HasPrefix(accounting["handle"], "ccr") ||
		beforeErr != nil || afterErr != nil || after >= before {
		t.Fatalf("snapshot missing efficient actionable state: uid=%q %v", uid, accounting)
	}

	act, err := runDirectHelper(baseEnv, []string{"act", uid, "click"})
	if err != nil {
		t.Fatalf("act subprocess could not reattach: %v\n%s", err, act)
	}
	var action struct {
		OK      bool `json:"ok"`
		Settled bool `json:"settled"`
	}
	if err := json.Unmarshal(firstLine(act), &action); err != nil || !action.OK || action.Settled {
		t.Fatalf("action result must be dispatched but unverified: %s err=%v", act, err)
	}

	evaluated, err := runDirectHelper(baseEnv, []string{"eval", "document.querySelector('h1').textContent"})
	if err != nil {
		t.Fatalf("eval subprocess could not reattach: %v\n%s", err, evaluated)
	}
	var result struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(firstLine(evaluated), &result); err != nil || result.Result != "Saved" {
		t.Fatalf("cross-process click did not mutate page: %s err=%v", evaluated, err)
	}

	closedOutput, err := runDirectHelper(baseEnv, []string{"close"})
	if err != nil {
		t.Fatalf("close subprocess: %v\n%s", err, closedOutput)
	}
	closed = true
	deadline := time.Now().Add(3 * time.Second)
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
	for chromeHealthy(endpoint) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if chromeHealthy(endpoint) {
		t.Fatal("browse close left detached Chrome running")
	}
}

func TestFailedFirstSnapshotClosesNewOwnedChrome(t *testing.T) {
	chrome := os.Getenv("CAVEMAN_BROWSE_CHROME")
	if chrome == "" {
		t.Skip("CAVEMAN_BROWSE_CHROME is required")
	}
	port := freePort(t)
	home := directTestHome(t)
	baseEnv := append(os.Environ(),
		"CAVEMAN_HOME="+home,
		"CAVEMAN_BROWSE_CHROME="+chrome,
		"CAVEMAN_BROWSE_PORT="+strconv.Itoa(port),
	)
	output, err := runDirectHelper(baseEnv, []string{"snapshot", "file:///etc/passwd"})
	if err == nil || !strings.Contains(output, "cave_browser_url_denied") {
		t.Fatalf("unsafe first snapshot did not fail closed: err=%v output=%s", err, output)
	}
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
	deadline := time.Now().Add(3 * time.Second)
	for chromeHealthy(endpoint) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if chromeHealthy(endpoint) {
		t.Fatal("failed first snapshot orphaned owned Chrome")
	}
	if _, err := os.Stat(home + "/browse-session.json"); !os.IsNotExist(err) {
		t.Fatalf("failed first snapshot persisted unusable state: %v", err)
	}
}

func chromeHealthy(endpoint string) bool { return browserWebSocket(endpoint) != "" }

func TestCloseOwnedChromeAfterTabCloses(t *testing.T) {
	if os.Getenv("CAVEMAN_BROWSE_CHROME") == "" {
		t.Skip("CAVEMAN_BROWSE_CHROME is required")
	}
	port := freePort(t)
	home := directTestHome(t)
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
	env := append(os.Environ(), "CAVEMAN_HOME="+home, "CAVEMAN_BROWSE_PORT="+strconv.Itoa(port), "CAVEMAN_BROWSE_CDP=")
	t.Cleanup(func() {
		if chromeHealthy(endpoint) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if driver, err := browse.NewCDPDriver(ctx, browse.CDPOptions{Endpoint: endpoint}); err == nil {
				_ = driver.Shutdown(ctx)
				_ = driver.Close()
			}
		}
	})
	// A legacy tab's data URL can exceed the discovery document size.
	page := "data:text/html," + url.PathEscape("<main><button>Save</button></main><!--"+strings.Repeat("x", 72<<10)+"-->")
	if out, err := runDirectHelper(env, []string{"snapshot", page, "Save"}); err != nil {
		t.Fatalf("snapshot: %v\n%s", err, out)
	}
	path := filepath.Join(home, "browse-session.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state directState
	if err := json.Unmarshal(data, &state); err != nil || !state.Owned || state.Endpoint != endpoint || state.TargetID == "" {
		t.Fatal("expected a saved tab on the owned browser")
	}
	// A snapshot over legacy state can retain ownership while its tab exists.
	state.BrowserWS = ""
	legacy, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runDirectHelper(env, []string{"snapshot", page, "Save"}); err != nil {
		t.Fatalf("snapshot with legacy state: %v", err)
	}
	data, err = os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &state) != nil || !state.Owned || state.BrowserWS == "" {
		t.Fatal("snapshot did not upgrade the owned browser identity")
	}
	// Simulate an older browser using this same port. The live browser must
	// survive even though the saved tab ID is still valid.
	state.BrowserWS += "-old"
	stale, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runDirectHelper(env, []string{"close"}); err != nil || !chromeHealthy(endpoint) {
		t.Fatalf("close with stale identity: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale state still present: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// The initial blank tab keeps Chrome alive after the snapshot tab exits.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tab, err := browse.NewCDPDriver(ctx, browse.CDPOptions{Endpoint: endpoint, TargetID: state.TargetID})
	if err != nil {
		t.Fatal(err)
	}
	if err := tab.Close(); err != nil || !chromeHealthy(endpoint) {
		t.Fatalf("expected the browser to outlive its tab: %v", err)
	}
	// A later shell may have a different CDP override.
	env = append(env, "CAVEMAN_BROWSE_CDP=http://127.0.0.1:1")
	if out, err := runDirectHelper(env, []string{"close"}); err != nil {
		t.Fatalf("close after tab exit: %v\n%s", err, out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("session state still present: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for chromeHealthy(endpoint) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if chromeHealthy(endpoint) {
		t.Fatal("close left the owned browser running")
	}
}

func TestCloseNeverShutsExternalCDPEndpoint(t *testing.T) {
	chrome := os.Getenv("CAVEMAN_BROWSE_CHROME")
	if chrome == "" {
		t.Skip("CAVEMAN_BROWSE_CHROME is required")
	}
	port := freePort(t)
	home := directTestHome(t)
	t.Setenv("CAVEMAN_HOME", home)
	t.Setenv("CAVEMAN_BROWSE_CHROME", chrome)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	// Keep CLI helpers separate from the process that launches the external fixture.
	helperEnv := os.Environ()
	monitorChrome(t)
	_ = launchDirectChrome(logger, port)
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
	deadline := time.Now().Add(5 * time.Second)
	for !chromeHealthy(endpoint) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !chromeHealthy(endpoint) {
		t.Fatal("external test Chrome did not start")
	}
	t.Cleanup(func() {
		driver, err := browse.NewCDPDriver(context.Background(), browse.CDPOptions{Endpoint: endpoint})
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = driver.Shutdown(ctx)
	})
	baseEnv := append(helperEnv, "CAVEMAN_BROWSE_CDP="+endpoint)
	pageURL := "data:text/html," + url.PathEscape(`<main><button>External</button></main>`)
	if output, err := runDirectHelper(baseEnv, []string{"snapshot", pageURL, "External"}); err != nil {
		t.Fatalf("external snapshot: %v\n%s", err, output)
	}
	closed, err := runDirectHelper(baseEnv, []string{"close"})
	if err != nil || !strings.Contains(closed, "external CDP browser left running") {
		t.Fatalf("external close result: err=%v output=%s", err, closed)
	}
	if !chromeHealthy(endpoint) {
		t.Fatal("close terminated externally owned Chrome")
	}
}

func runDirectHelper(baseEnv []string, args []string) (string, error) {
	b, _ := json.Marshal(args)
	env := append(append([]string{}, baseEnv...), directHelperArgsEnv+"="+string(b))
	cmd := exec.Command(os.Args[0], "-test.run=^TestDirectCLIHelper$")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func firstLine(output string) []byte {
	line, _, _ := strings.Cut(output, "\n")
	return []byte(line)
}

// snapshotAccounting reads the trailing `caveman key=value …` line the direct
// CLI prints under the AX view.
func snapshotAccounting(t *testing.T, snapshot string) map[string]string {
	t.Helper()
	cut := strings.LastIndex(snapshot, "\ncaveman ")
	if cut < 0 {
		t.Fatalf("snapshot output has no accounting line: %q", snapshot)
	}
	out := map[string]string{}
	for _, field := range strings.Fields(strings.TrimPrefix(strings.TrimSpace(snapshot[cut+1:]), "caveman ")) {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			t.Fatalf("malformed accounting field %q", field)
		}
		out[key] = value
	}
	return out
}

func compactUID(snapshot, name string) string {
	re := regexp.MustCompile(`(?m)^\s*\[([^]]+)\]\s+[^\n]*` + regexp.QuoteMeta(strconv.Quote(name)))
	match := re.FindStringSubmatch(snapshot)
	if len(match) == 2 {
		return match[1]
	}
	return ""
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}
