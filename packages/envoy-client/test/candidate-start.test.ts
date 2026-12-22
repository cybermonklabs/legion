import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { reportCandidateStartFailure } from "./candidate-start";
import { PartNotReady } from "./envoy-stack";

// The Actions result proof's sandbox workflow prints the driver's stderr into its job log, so a
// child's text, which can hold a secret, must never reach it.
test("the candidate's start failure is one line per failure, naming the part or the stage, never child text", () => {
  const secret = fixtureSecret("childlog");
  const lines: string[] = [];
  const report = (failure: unknown) =>
    reportCandidateStartFailure("Dispatch stack", failure, (line) => lines.push(line));
  report(new PartNotReady("Dispatch", { kind: "guard" }, `booting ${secret}`));
  report(new PartNotReady("Dispatch", { kind: "exited", status: 3 }, `panic ${secret}`));
  report(new PartNotReady("Dispatch", { kind: "stopped" }, ""));
  report(new Error(`go build ./cmd/dispatch exited 1: undefined: ${secret}`));
  expect(lines).toHaveLength(4);
  expect(lines.filter((line) => line.includes(secret))).toEqual([]);
  expect(new Set(lines.slice(0, 3)).size).toBe(3);
  expect(lines[1]).toContain("(3)");
  expect(lines[3]).toContain("Dispatch stack");
  expect(lines[3]).not.toContain("go build");
});
