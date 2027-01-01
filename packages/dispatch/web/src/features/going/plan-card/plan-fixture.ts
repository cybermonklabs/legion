import { ApiError } from "../../../api/client";
import type { ChangePlan, ChangeRun, PlanRow, PlanValue } from "./run-api";

// What the server answers a read of a run it does not hold.
export function runGone(): ApiError {
  return new ApiError(404, { code: "GOING_RUN_NOT_FOUND", error: "no such run" });
}

export function planRow(row: number, shape: Partial<PlanRow> = {}): PlanRow {
  return {
    after: { priority: 1 },
    arguments: { body: { priority: 1 }, method: "PATCH", path: "/api/v2/issues/DEMO-15" },
    before: { priority: null, priority_from: null, resolved_priority: null },
    class: "field",
    fields: ["priority"],
    issue: "DEMO-15",
    item: "DEMO-15",
    needs: [],
    row,
    state: "waiting",
    tool: "dispatch",
    undoable: true,
    ...shape,
  };
}

export function fieldRow(
  row: number,
  body: Readonly<Record<string, unknown>>,
  shape: Partial<PlanRow> = {}
): PlanRow {
  const issue = shape.issue ?? "DEMO-15";
  return planRow(row, {
    arguments: { body, method: "PATCH", path: `/api/v2/issues/${issue}` },
    editable: Object.keys(body),
    fields: Object.keys(body),
    issue,
    item: issue,
    ...shape,
  });
}

export function callRow(
  row: number,
  method: string,
  path: string,
  values: readonly PlanValue[],
  shape: Partial<PlanRow> = {}
): PlanRow {
  const body = Object.fromEntries(
    values.filter((value) => value.in === "body").map((value) => [value.name, value.value])
  );
  return planRow(row, {
    after: body,
    arguments: { body, method, path },
    before: null,
    class: "call",
    editable: values.filter((value) => value.editable).map((value) => value.name),
    fields: Object.keys(body),
    issue: undefined,
    item: path,
    tool: "dispatch",
    values: [...values],
    ...shape,
  });
}

export function newIssueCall(
  row: number,
  body: Readonly<Record<string, unknown>>,
  shape: Partial<PlanRow> = {}
): PlanRow {
  const sent: Readonly<Record<string, unknown>> = { project: "DEMO", ...body };
  return planRow(row, {
    after: Object.fromEntries(Object.entries(sent).filter(([name]) => name !== "project")),
    arguments: { body: sent, method: "POST", path: "/api/v2/issues" },
    before: null,
    class: "create_plain",
    editable: Object.keys(sent)
      .filter((name) => !/^\$\d+$/u.test(String(sent[name])))
      .sort(),
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
    tool: "dispatch",
    ...shape,
  });
}

export const commentCall = callRow(
  0,
  "POST",
  "/api/v2/issues/DEMO-1/comments",
  [
    { editable: false, in: "path", label: "issue", name: "key", type: "string", value: "DEMO-1" },
    {
      editable: true,
      in: "body",
      label: "comment",
      name: "body",
      type: "string",
      value: "The ferry is late.",
    },
  ],
  {
    issue: "DEMO-1",
    says: "Comment on: issue DEMO-1; comment The ferry is late.",
  }
);

export const documentEditCall = callRow(
  0,
  "POST",
  "/api/v2/artifacts/a-spec/edits",
  [
    {
      editable: false,
      in: "path",
      label: "document",
      name: "id",
      shown: "the spec of DEMO-7",
      type: "string",
      value: "a-spec",
    },
    {
      editable: false,
      in: "body",
      label: "change",
      name: "ops",
      shown: "at the end: “Column order is saved for each person.”",
      value: [{ after: "end", markdown: "Column order is saved for each person.", op: "insert" }],
    },
  ],
  {
    says: "Edit: document the spec of DEMO-7; change at the end: “Column order is saved for each person.”",
  }
);

export const broadcastCall = callRow(
  0,
  "POST",
  "/api/v2/broadcasts",
  [
    { editable: true, in: "body", name: "body", type: "string", value: "Standup moves to ten." },
    { editable: true, in: "body", name: "delivery", type: "string", value: "aside" },
    { editable: true, in: "body", name: "session_ids", type: "array", value: ["s-ana", "s-ben"] },
  ],
  {
    says: "Send a message to agent sessions: body Standup moves to ten.; delivery aside; session ids s-ana, s-ben",
    undoable: false,
  }
);

export const issueCall = callRow(
  0,
  "PATCH",
  "/api/v2/issues/DEMO-15",
  [
    { editable: false, in: "path", name: "key", type: "string", value: "DEMO-15" },
    { editable: false, in: "body", name: "labels", type: "array", value: ["export"] },
    { editable: true, in: "body", name: "priority", type: "integer", value: 2 },
    {
      allowed: ["todo", "in_progress", "done"],
      editable: true,
      in: "body",
      name: "status",
      type: "string",
      value: "todo",
    },
    { editable: true, in: "body", name: "title", type: "string", value: "Export the board" },
    { editable: true, in: "query", name: "notify", type: "boolean", value: false },
  ],
  {
    issue: "DEMO-15",
    says: "Change an issue: key DEMO-15; labels export; priority 2; status todo; title Export the board; notify false",
  }
);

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
