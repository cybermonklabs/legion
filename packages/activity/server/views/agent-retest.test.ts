import { expect, test } from "bun:test";
import { type CohortRow, estimate } from "./when-done-model";

const at = 1000;
const base: CohortRow = {
  project: "VX",
  issue_key: "VX-1",
  title: "One",
  issue_type: "proof",
  status: "todo",
  first_claim_ms: null,
  durations: [["VX-3", 100]],
};

test("why a tree range is absent counts comparable issues once across repeated cohorts", () => {
  expect(estimate([], at)).toMatchObject({
    treeRangeMs: null,
    treeRangeUnavailable: { code: "no_open_issues", comparableCases: 0 },
  });
  expect(estimate([base, { ...base, issue_key: "VX-2" }], at)).toMatchObject({
    treeRangeMs: null,
    treeRangeUnavailable: { code: "insufficient_comparable_cases", comparableCases: 1 },
  });
  const history: [string, number][] = [
    ["VX-3", 100],
    ["VX-4", 200],
    ["VX-5", 300],
    ["VX-6", 400],
    ["VX-7", 500],
  ];
  expect(estimate([{ ...base, durations: history, first_claim_ms: 750 }], at)).toMatchObject({
    treeRangeMs: null,
    treeRangeUnavailable: { code: "insufficient_remaining_cases", comparableCases: 5 },
  });
  expect(estimate([{ ...base, durations: history }], at).treeRangeUnavailable).toBeNull();
});
