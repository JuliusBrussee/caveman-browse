package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JuliusBrussee/caveman-browse"
	"github.com/JuliusBrussee/caveman/mcp"
)

func TestOpenRecoveryStoreCreatesFreshCavemanHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "new", "caveman-home")
	t.Setenv("CAVEMAN_HOME", home)
	t.Setenv("CAVEMAN_CCR_DB", "")
	t.Setenv("CAVEMAN_BROWSE_EPHEMERAL", "")
	store, err := openRecoveryStore()
	if err != nil {
		t.Fatalf("fresh home must open recovery store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "ccr.db")); err != nil {
		t.Fatalf("recovery DB missing in fresh home: %v", err)
	}
}

func TestSaveDirectStateIsPrivateAndComplete(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CAVEMAN_HOME", home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	want := directState{
		Endpoint:  "http://127.0.0.1:9444",
		BrowserWS: "ws://127.0.0.1:9444/devtools/browser/original",
		TargetID:  "target-1",
		Targets:   map[string]browse.Target{"ua": {BackendDOMNodeID: 10}},
		Owned:     true,
	}
	saveDirectState(logger, want)
	info, err := os.Stat(statePath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode=%o want 600", info.Mode().Perm())
	}
	b, err := os.ReadFile(statePath())
	if err != nil {
		t.Fatal(err)
	}
	var got directState
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("state file is not complete JSON: %v", err)
	}
	if got.Endpoint != want.Endpoint || got.TargetID != want.TargetID || got.Targets["ua"].BackendDOMNodeID != 10 || !got.Owned {
		t.Fatalf("state drifted: %+v", got)
	}
	unexpectedLookup := func(string) bool {
		t.Fatal("a saved browser identity should not require a live tab")
		return false
	}
	if directStateOwnsEndpoint(want.Endpoint, "ws://127.0.0.1:9444/devtools/browser/replacement", unexpectedLookup) {
		t.Fatal("ownership transferred to another browser on the same port")
	}
	if !directStateOwnsEndpoint(want.Endpoint, want.BrowserWS, unexpectedLookup) {
		t.Fatal("owned endpoint was not recognized from private state")
	}
}

func TestSaveDirectStateKeepsZeroTargetSessionCloseable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CAVEMAN_HOME", home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	saveDirectState(logger, directState{
		Endpoint: "http://127.0.0.1:9555",
		TargetID: "target-empty",
		Targets:  map[string]browse.Target{},
		Owned:    true,
	})
	b, err := os.ReadFile(statePath())
	if err != nil {
		t.Fatal(err)
	}
	var got directState
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.TargetID != "target-empty" || got.Targets == nil || len(got.Targets) != 0 || !got.Owned {
		t.Fatalf("zero-target session state was dropped: %+v", got)
	}
}

// TestRunUntilSignalReturnsOnContextDoneWithoutWaitingForServe pins the signal-handler gap:
// in is an unclosed pipe, mimicking stdin with no EOF, so only the ctx.Done() branch returns.
func TestRunUntilSignalReturnsOnContextDoneWithoutWaitingForServe(t *testing.T) {
	srv := mcp.NewServer("test", nil, nil)
	in, _ := io.Pipe() // never written to, never closed

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // simulates a signal having already arrived

	done := make(chan error, 1)
	go func() { done <- runUntilSignal(ctx, srv, in, io.Discard) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUntilSignal returned an error on ctx.Done(): %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runUntilSignal did not return after ctx was done; it is still blocked on Serve reading a stalled input, so a terminating signal would never let main's deferred Close calls run")
	}
}

// TestRunUntilSignalReturnsServeError confirms the ordinary EOF path is unchanged:
// runUntilSignal still reports Serve's own result when in reaches EOF first.
func TestRunUntilSignalReturnsServeError(t *testing.T) {
	srv := mcp.NewServer("test", nil, nil)
	in, w := io.Pipe()
	_ = w.Close() // immediate EOF

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- runUntilSignal(ctx, srv, in, io.Discard) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUntilSignal returned an unexpected error on EOF: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runUntilSignal did not return on Serve's own EOF completion")
	}
}
