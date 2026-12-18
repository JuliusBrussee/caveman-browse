import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { gradeAnswer } from "../benchmarks/agentloop/grade.mjs";

const tasks = JSON.parse(readFileSync(new URL("../benchmarks/agentloop/tasks.json", import.meta.url)));
const done = { code: 0, signal: null };

for (const [id, expected] of [
  ["dashboard-count", "12"],
  ["dashboard-lookup", "Customer 173 | EUR 193.00"],
  ["checkout-fill", "Saved agent@example.com pro"],
]) {
  test(`accept the exact final answer for ${id}`, () => {
    const task = tasks.find((task) => task.id === id);
    const answer = `ANSWER: ${expected}`;
    const payload = { subtype: "success", is_error: false, result: `Explanation\r\n${answer}\r\n` };
    assert.deepEqual(gradeAnswer(task, payload, done), { passed: true, answer });
  });
}

for (const [id, result] of [
  ["dashboard-count", "ANSWER: 120"],
  ["dashboard-count", "ANSWER: 112"],
  ["dashboard-count", "Initially counted 12.\nANSWER: 13"],
  ["dashboard-count", "There are 12 matching rows."],
  ["dashboard-count", "ANSWER: 12\nANSWER: 13"],
  ["dashboard-lookup", "ANSWER: Customer 173 | EUR 1930.00"],
  ["dashboard-lookup", "ANSWER: Customer 173 | €193.00"],
  ["dashboard-lookup", "ANSWER: Customer 1730 | EUR 193.00"],
  ["checkout-fill", "ANSWER: Saved agent@example.com pro failed"],
]) {
  test(`reject wrong final answer: ${id}/${result}`, () => {
    assert.equal(gradeAnswer(tasks.find((task) => task.id === id), { subtype: "success", result }, done).passed, false);
  });
}

test("reject incomplete, errored, killed, and malformed runs", () => {
  const task = tasks.find((task) => task.id === "dashboard-count");
  const payload = { subtype: "success", result: "ANSWER: 12" };
  for (const run of [{ code: 1 }, { code: null, signal: "SIGKILL" }, {}]) {
    assert.equal(gradeAnswer(task, payload, run).passed, false);
  }
  for (const extra of [{ subtype: "error_max_turns" }, { is_error: true }, { is_error: "true" }, { result: 12 }, { result: null }]) {
    assert.equal(gradeAnswer(task, { ...payload, ...extra }, done).passed, false);
  }
  assert.equal(gradeAnswer({}, payload, done).passed, false);
  assert.equal(gradeAnswer(task, { ...payload, result: "Explanation\r\nANSWER: 12\r\n" }, done).passed, true);
});
