import { expect, test } from "bun:test";

import { comparableGaps, type RoundReceipt } from "./rounds-model";
import { type CohortRow, estimate } from "./when-done-model";

test("forecast reports the middle half and does not guess from fewer than five cases", () => {
  const day = 86_400_000;
  const record = (
    issue_key: string,
    durations: number[],
    first_claim_ms: number | null = null
  ): CohortRow => ({
    project: "VLX",
    issue_key,
    title: issue_key,
    issue_type: "proof",
    status: "todo",
    first_claim_ms,
    durations: durations.map((value, index) => [`CASE-${index}`, value * day]),
  });
  const at = 10 * day;
  const result = estimate([record("VLX-1", [1, 2, 3, 4, 5]), record("VLX-2", [9])], at);
  expect(result.issues[0]).toMatchObject({ sampleCount: 5, rangeMs: [2 * day, 4 * day] });
  expect(result.issues[1]).toMatchObject({ sampleCount: 1, rangeMs: null });
  expect(result.treeRangeMs).toBeNull();
  const complete = estimate(
    [record("VLX-3", [2, 2, 2, 2, 2], at - day), record("VLX-4", [3, 3, 3, 3, 3])],
    at
  );
  expect(complete.treeRangeMs).toEqual([at + 3 * day, at + 3 * day]);
  const beyond = estimate([record("VLX-3", [1, 2, 3, 4, 5], at - 3 * day)], at);
  expect(beyond.issues[0]?.sampleCount).toBe(5);
  expect(beyond.treeRangeMs).toBeNull();
});

test("round gaps need adjacent reruns, the same check and a nonnegative exact span", () => {
  const check = (
    id: string,
    attempt: number,
    start: number,
    end: number,
    workflowId = "11"
  ): RoundReceipt => ({
    repo: "example/project",
    number: 2,
    id,
    kind: "check",
    label: "Test",
    verdict: "success",
    revision: "same-revision",
    workflow: "CI",
    run_id: workflowId,
    attempt,
    at: start,
    started_at_ms: start,
    ended_at_ms: end,
    source: `https://github.com/example/project/runs/${id}`,
  });
  expect(
    comparableGaps([
      check("one", 1, 1_000, 2_000),
      check("two", 2, 2_600, 3_000),
      check("independent", 3, 4_000, 5_000, "22"),
      check("overlap", 3, 2_800, 3_700),
      check("missing-predecessor", 5, 6_000, 7_000),
    ])
  ).toEqual([{ afterId: "one", beforeId: "two", gapMs: 600 }]);
  expect(
    comparableGaps([
      check("one", 1, 1_000, 2_000),
      check("copy", 1, 1_000, 2_000),
      check("two", 2, 2_600, 3_000),
    ])
  ).toEqual([]);
});
