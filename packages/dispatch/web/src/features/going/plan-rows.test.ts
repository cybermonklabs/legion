import { expect, test } from "bun:test";
import type { paths } from "@legion/contracts/dispatch-api-v2";

import {
  documentChange,
  editedDraft,
  newIssueTitles,
  type Plan,
  type PlanDraft,
  type PlanRow,
  type RowEdits,
  rowChanges,
  toggledDraft,
} from "./plan-rows";

type EditArtifact =
  paths["/api/v2/artifacts/{id}/edits"]["post"]["requestBody"]["content"]["application/json"];

function waitingPlan(rows: PlanRow[]) {
  return {
    mode: "ask",
    plan: 1,
    rows,
    run: "run-1",
    state: "waiting",
    summary: "Update the runbook.",
    version: "reviewed-version",
  } satisfies Plan;
}

function update(
  row: number,
  issue: string,
  args: RowEdits,
  before: PlanRow["before"],
  after: PlanRow["after"],
  needs: number[] = []
): PlanRow {
  return {
    after,
    arguments: { issue, ...args },
    before,
    class: "field",
    fields: Object.keys(args),
    issue,
    item: issue,
    needs,
    row,
    state: "waiting",
    tool: "dispatch_issue_update",
  };
}

function draftOf(plan: Plan, unticked: number[], edits: [number, RowEdits][]): PlanDraft {
  return { edits: new Map(edits), plan: plan.plan, run: plan.run, unticked: new Set(unticked) };
}

test("unticking wire row zero unticks transitive dependents and leaves independent rows alone", () => {
  const move = update(1, "DEMO-10", { parent: "$0" }, { parent: "DEMO-9" }, { parent: "$0" }, [0]);
  const plan = waitingPlan([
    {
      after: { title: "New parent" },
      arguments: { project: "DEMO", title: "New parent" },
      before: null,
      class: "create_plain",
      fields: ["issue"],
      item: "DEMO",
      needs: [],
      row: 0,
      state: "waiting",
      tool: "dispatch_issue",
    },
    move,
    update(
      2,
      "DEMO-20",
      { title: "New independent title" },
      { title: "Independent title" },
      { title: "New independent title" }
    ),
    update(
      3,
      "DEMO-11",
      { title: "After the move" },
      { title: "Before the move" },
      { title: "After the move" },
      [1]
    ),
    update(
      4,
      "DEMO-21",
      { title: "Already excluded" },
      { title: "Original" },
      { title: "Already excluded" }
    ),
  ]);
  const draft = draftOf(plan, [4], [[2, { title: "Edited independent title" }]]);

  const next = toggledDraft(draft, plan.rows, 0);

  expect([...next.unticked].sort((left, right) => left - right)).toEqual([0, 1, 3, 4]);
  expect(plan.rows.filter((row) => !next.unticked.has(row.row)).map((row) => row.row)).toEqual([2]);
  expect(plan.rows.map(({ row }) => row)).toEqual([0, 1, 2, 3, 4]);
  expect([...draft.unticked]).toEqual([4]);
  expect([...next.edits]).toEqual([[2, { title: "Edited independent title" }]]);
  expect(rowChanges(move, undefined, newIssueTitles(plan.rows, next))).toMatchObject([
    { field: "parent", nowWords: "DEMO-9", nextWords: "New parent (new)" },
  ]);
  expect([...toggledDraft(next, plan.rows, 3).unticked]).toEqual([4]);
  // E6 owns display numbering: row labels stay 1–5, with display row 3 still selected.
});

test("editing a proposed priority keeps the observed inherited priority and unrelated fields", () => {
  const row = update(
    0,
    "DEMO-10",
    { priority: 2, title: "New title" },
    { priority: null, resolved_priority: 3, priority_from: "DEMO-9", title: "Old title" },
    { priority: 2, title: "New title" }
  );
  const plan = waitingPlan([
    row,
    update(
      1,
      "DEMO-20",
      { title: "New independent title" },
      { title: "Independent title" },
      { title: "New independent title" }
    ),
    update(
      2,
      "DEMO-21",
      { title: "Already excluded" },
      { title: "Original" },
      { title: "Already excluded" }
    ),
  ]);
  const draft = draftOf(plan, [2], [[1, { title: "Edited independent title" }]]);
  const newIssues = new Map<number, string>();
  const currentPriority = { own: null, level: 3, from: "DEMO-9" };
  const title = {
    field: "title",
    now: "Old title",
    next: "New title",
    nowWords: "Old title",
    nextWords: "New title",
    edited: false,
  };

  const original = rowChanges(row, draft.edits.get(0), newIssues);
  expect(original).toMatchObject([
    {
      field: "priority",
      now: null,
      next: 2,
      nowWords: "P3, from DEMO-9",
      nextWords: "P2",
      edited: false,
      priorityNow: currentPriority,
      priorityNext: { own: 2, level: 2, from: null },
    },
    title,
  ]);

  const next = editedDraft(draft, 0, "priority", 1);
  expect(next.edits.get(0)).toEqual({ priority: 1 });
  expect(next.edits.get(1)).toEqual({ title: "Edited independent title" });
  expect(next.edits.size).toBe(2);
  expect([...draft.edits]).toEqual([[1, { title: "Edited independent title" }]]);
  expect([...next.unticked]).toEqual([2]);
  expect([...draft.unticked]).toEqual([2]);
  expect(rowChanges(row, next.edits.get(0), newIssues)).toMatchObject([
    {
      field: "priority",
      now: null,
      next: 1,
      nowWords: "P3, from DEMO-9",
      nextWords: "P1",
      edited: true,
      priorityNow: currentPriority,
      priorityNext: { own: 1, level: 1, from: null },
    },
    title,
  ]);
  expect(row).toMatchObject({
    arguments: { issue: "DEMO-10", priority: 2, title: "New title" },
    before: { priority: null, resolved_priority: 3, priority_from: "DEMO-9", title: "Old title" },
    after: { priority: 2, title: "New title" },
    item: "DEMO-10",
    issue: "DEMO-10",
    needs: [],
  });
  expect(plan.version).toBe("reviewed-version");
});

test("a two-block document edit separates its own sentences from both ordered diff pairs", () => {
  const edit = {
    ops: [
      {
        op: "replace",
        find: "The review window is three days.",
        with: "The review window is seven days.",
      },
      {
        op: "replace",
        find: "Approval comes from the team lead.",
        with: "Approval comes from the on-call reviewer.",
      },
    ],
    summary: "Extend the review window to seven days. Require approval from the on-call reviewer.",
  } satisfies EditArtifact;

  // Model input only: E4 does not store document rows. F2 must exercise its live adapter.
  const change = documentChange(
    {
      tool: "dispatch_doc_edit",
      arguments: { artifact: "0190c7d2-1111-7222-8333-444444444444", ...edit },
    },
    "Update the runbook."
  );

  expect(change?.sentences).toBe(
    "Extend the review window to seven days. Require approval from the on-call reviewer."
  );
  expect(change?.pieces).toEqual([
    { removed: "The review window is three days.", added: "The review window is seven days." },
    {
      removed: "Approval comes from the team lead.",
      added: "Approval comes from the on-call reviewer.",
    },
  ]);
  // E6 must assert details.open === false, sentences outside the fold, and both pairs in order on open.
});
