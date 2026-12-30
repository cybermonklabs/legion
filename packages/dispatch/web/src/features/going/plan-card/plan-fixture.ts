import type { ChangePlan, ChangeRun, PlanRow } from "./run-api";

export function planRow(row: number, shape: Partial<PlanRow> = {}): PlanRow {
  return {
    after: { priority: 1 },
    arguments: {},
    before: { priority: null, priority_from: null, resolved_priority: null },
    class: "field",
    fields: ["priority"],
    issue: "DEMO-15",
    item: "DEMO-15",
    needs: [],
    row,
    state: "waiting",
    tool: "dispatch_update_issue",
    undoable: true,
    ...shape,
  };
}

export function changePlan(rows: readonly PlanRow[], shape: Partial<ChangePlan> = {}): ChangePlan {
  return {
    mode: "ask",
    plan: 1,
    rows: [...rows],
    run: "run-1",
    state: "waiting",
    summary: "The plan sets the priority.",
    titles: { "DEMO-1": "Footnotes in documents", "DEMO-15": "Export the board as CSV" },
    version: "v1",
    ...shape,
  };
}

export function changeRun(shape: Partial<ChangeRun> = {}): ChangeRun {
  return {
    continues: null,
    conversation: "conversation-1",
    created_at: "2026-12-28T20:00:00Z",
    finished_at: null,
    first_step_at: null,
    first_text_at: null,
    id: "run-1",
    issues: [],
    level: "standard",
    line: "do",
    mode: "ask",
    state: "working",
    stop_reason: null,
    undoable: false,
    used: { calls: 0, tokens: 0, working_ms: 0 },
    words: "set this to P1",
    ...shape,
  };
}
