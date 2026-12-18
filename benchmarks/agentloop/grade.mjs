// Grade the requested final answer, never incidental text elsewhere in a run.
export function gradeAnswer(task, payload, run) {
  const lastLine = typeof payload.result === "string"
    ? payload.result.trim().split(/\r?\n/).pop().trim()
    : "";
  const value = lastLine.startsWith("ANSWER: ") ? lastLine.slice(8) : null;
  return {
    answer: value === null ? null : lastLine,
    passed: run.code === 0 && !run.signal && payload.subtype === "success"
      && (payload.is_error === undefined || payload.is_error === false)
      && typeof task.expectedAnswer === "string"
      && value === task.expectedAnswer,
  };
}
