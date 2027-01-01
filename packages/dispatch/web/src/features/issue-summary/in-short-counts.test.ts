import { expect, test } from "bun:test";

import type { CheckBlock, IssueCheckResults } from "../../api/types";
import { check, result } from "../issue-page/verification-filter/verification-fixtures";
import { inShortCounts, type TreeCheck } from "./in-short-counts";

const NO_PLAN = { artifacts: [], plan_artifact_id: "", verification_artifact_id: "" };

function answer(checks: readonly CheckBlock[]): IssueCheckResults {
  return {
    checks: [...checks],
    issue: "CORE-1",
    verification_artifact_id: "artifact-verification",
  };
}

function counted(checks: readonly CheckBlock[], treeChecks: readonly TreeCheck[] | undefined) {
  return inShortCounts({
    issue: NO_PLAN,
    planBlocks: undefined,
    results: answer(checks),
    treeChecks,
  })?.checks;
}

test("the number counts the document's checks and the tree's checks, a check in both once by its block", () => {
  const document = [check({ block_id: "c1" }), check({ block_id: "c2" })];
  const tree: TreeCheck[] = [{ block: "c2" }, { block: undefined }, { block: undefined }];
  expect(counted(document, tree)?.count).toBe(4);
  expect(counted([], tree)?.count).toBe(3);
  expect(counted(document, [])?.count).toBe(2);
  expect(counted([], []), "nothing to count says the row's empty line").toBeUndefined();
});

test("while the tree's checks are unread the number is left out, and the empty line is not written", () => {
  const unread = counted([], undefined);
  expect(unread).toEqual({ count: undefined, states: [] });
  const passed = check({ block_id: "c1", results: [result({ id: "r1" })] });
  expect(counted([passed], undefined)).toEqual({
    count: undefined,
    states: [{ count: 1, state: "passed" }],
  });
});

test("a state is counted only for a check that has a result", () => {
  const passed = check({ block_id: "c1", results: [result({ id: "r1", check_block_id: "c1" })] });
  const failed = check({
    block_id: "c2",
    pass_stands: { answer: "no" },
    results: [result({ check_block_id: "c2", id: "r2", verdict: "fail" })],
  });
  const none = check({ block_id: "c3" });
  const unsure = check({ block_id: "c4", pass_stands: { answer: "unknown" } });
  expect(counted([passed, failed, none, unsure], [{ block: undefined }])).toEqual({
    count: 5,
    states: [
      { count: 1, state: "failed" },
      { count: 1, state: "passed" },
    ],
  });
});

test("the counts wait for the results, and for the plan's blocks when the issue has a plan", () => {
  expect(
    inShortCounts({ issue: NO_PLAN, planBlocks: undefined, results: undefined, treeChecks: [] })
  ).toBeUndefined();
  const plan = {
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-plan",
    issue_key: "CORE-1",
    kind: "doc" as const,
    name: "plan.md",
    primary: false,
    project: "CORE",
    ref_key: "artifact:artifact-plan",
    session_id: null,
    slug: "plan-md",
    versions: [],
  };
  const issue = { ...NO_PLAN, artifacts: [plan], plan_artifact_id: plan.id };
  const results = answer([]);
  expect(inShortCounts({ issue, planBlocks: undefined, results, treeChecks: [] })).toBeUndefined();
  const task = (id: string) => ({
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "plan_task",
  });
  expect(
    inShortCounts({ issue, planBlocks: [task("t1"), task("t2")], results, treeChecks: [] })?.plan
  ).toEqual({ count: 2, unit: "steps" });
});
