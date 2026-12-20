import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { withNamedLogs } from "./named-logs";

const dir = temporaryDirectory("named-logs");

test("a failed run that names a service's log carries that log's lines", () => {
  const log = path.join(dir, "listener.log");
  writeFileSync(log, "listener: the NATS server runs no JetStream\n");
  const output = `skill-scenarios: the Envoy listener to answer /v1/sessions: the process exited; see ${log}\n`;
  expect(withNamedLogs(output)).toBe(
    `${output}--- ${log} (1 line) ---\nlistener: the NATS server runs no JetStream\n`
  );
});

test("a named log that cannot be read is named with the reason, not left out", () => {
  const log = path.join(dir, "never-written.log");
  const output = `fail: the quick service: the process exited; see ${log}\n`;
  expect(withNamedLogs(output)).toStartWith(`${output}--- ${log}: ENOENT`);
});

test("a long log keeps its last lines and says how many it left out", () => {
  const log = path.join(dir, "long.log");
  writeFileSync(log, Array.from({ length: 300 }, (_, i) => `line ${i + 1}\n`).join(""));
  const kept = withNamedLogs(`see ${log}\n`, 200);
  expect(kept).toContain(`--- ${log} (the last 200 of 300 lines) ---\nline 101\n`);
  expect(kept).toEndWith("line 300\n");
  expect(kept).not.toContain("line 100\n");
});

test("each log is added once, however often the output names it", () => {
  const log = path.join(dir, "twice.log");
  writeFileSync(log, "once\n");
  const output = `see ${log}\nsee ${log}; again\n`;
  expect(withNamedLogs(output)).toBe(`${output}--- ${log} (1 line) ---\nonce\n`);
});

test("output that names no log is returned as it is", () => {
  const output = "skill-scenarios: timed out after 60s waiting for the Envoy listener\n";
  expect(withNamedLogs(output)).toBe(output);
});
