import { expect, test } from "bun:test";
import { readCallEvidence } from "./fleet-call";

const wait = {
  id: "session",
  host: "box",
  tool: "wait",
  at: 5000,
  firstAt: 1000,
  count: 52,
  argumentSummary: "No arguments",
  intent: null,
};

test("keeps the full count and first matching time, without claiming a consecutive run", () => {
  expect(readCallEvidence(wait)).toEqual({
    host: "box",
    tool: "wait",
    at: 5000,
    firstAt: 1000,
    count: 52,
    detail: null,
    argumentSummary: "No arguments",
  });
});

test("does not disclose raw commands that could contain credentials", () => {
  expect(
    readCallEvidence({
      ...wait,
      tool: "bash",
      argumentSummary: "Stored command text; not shown here",
      intent: "Check the job",
    }).detail
  ).toBe("Check the job");
  expect(readCallEvidence({ ...wait, argumentSummary: null }).detail).toBeNull();
});
