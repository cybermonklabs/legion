import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import type { InboxRow, MyReplyThreadRow } from "../../api/types";
import type { InboxGroupBy, InboxSort } from "../refs/routes";
import { agentRow, replyRow } from "../threads/replies-fixture";
import {
  dimensionValue,
  dimensionValueLabel,
  filterCounts,
  inFieldFilter,
} from "./grouping";
import { issueAsk } from "./inbox-fixture";
import { useInboxTable } from "./inbox-table";
import type { InboxListRow } from "./list-row";

const viewer = "alice";
const titles = { agent: "Waiting on agents", human: "Waiting on you", later: "Snoozed" };
const now = Date.parse("2026-10-12T12:00:00Z");

function ask(overrides: Partial<InboxRow>): InboxListRow {
  return { ask: issueAsk(overrides), kind: "ask" };
}

function thread(overrides: Partial<MyReplyThreadRow>): InboxListRow {
  return { kind: "thread", thread: replyRow(overrides.thread_id ?? "t", overrides) };
}

function agentListRow(threadId: string): InboxListRow {
  return { kind: "thread", thread: agentRow(threadId) };
}

function tableRows(rows: InboxListRow[], by: InboxGroupBy, sort: InboxSort = "newest") {
  const hook = renderHook(() => useInboxTable(rows, sort, by, { now, titles, viewer }, false));
  const result = hook.result.current;
  hook.unmount();
  return result;
}

const keysOf = (rows: InboxListRow[], by: InboxGroupBy) =>
  tableRows(rows, by).bands.map(({ key }) => key);

test("every dimension reads the same word off an ask and off a thread", () => {
  const p1 = ask({ id: "a", issue_key: "CORE-1", priority: 1, urgency: "high" });
  const agentThread = agentListRow("t1");

  expect(dimensionValue(p1, "priority", viewer)).toBe("P1");
  expect(dimensionValue(p1, "urgency", viewer)).toBe("high");
  expect(dimensionValue(p1, "type", viewer)).toBe("question");
  expect(dimensionValue(p1, "project", viewer)).toBe("CORE");
  expect(dimensionValue(p1, "assignee", viewer)).toBe("alice");

  expect(dimensionValue(agentThread, "priority", viewer)).toBe("none");
  expect(dimensionValue(agentThread, "urgency", viewer)).toBe("none");
  expect(dimensionValue(agentThread, "type", viewer)).toBe("reply");
  expect(dimensionValue(agentThread, "project", viewer)).toBe("none");
  expect(dimensionValue(agentThread, "assignee", viewer)).toBe("alice");
});

test("a sort puts its field first, none last, and orders a tie newest first", () => {
  const p0 = ask({ created_at: "2026-10-01T00:00:00Z", id: "p0", priority: 0 });
  const p2old = ask({ created_at: "2026-10-02T00:00:00Z", id: "p2-old", priority: 2 });
  const p2new = ask({ created_at: "2026-10-03T00:00:00Z", id: "p2-new", priority: 2 });
  const none = ask({ created_at: "2026-10-09T00:00:00Z", id: "none", priority: null });

  expect(tableRows([none, p2old, p0, p2new], "none", "priority").shown.map(rowKey)).toEqual([
    "p0",
    "p2-new",
    "p2-old",
    "none",
  ]);
  expect(tableRows([p0, p2old, none, p2new], "none").shown.map(rowKey)).toEqual([
    "none",
    "p2-new",
    "p2-old",
    "p0",
  ]);
});

function rowKey(row: InboxListRow): string {
  if (row.kind === "ask") return row.ask.id;
  return row.kind === "answered" ? row.answered.id : row.thread.thread_id;
}

test("rank keeps triage first and groups by live identity rather than label or P-level", () => {
  const older = { id: "old", name: "Same title", rank: "a" };
  const urgent = { id: "later", name: "Same title", rank: "Z" };
  const rows: InboxListRow[] = [
    { kind: "ask", ask: { ...issueAsk({ id: "old", priority: 0 }), priority_rank: older } },
    { kind: "thread", thread: { ...replyRow("reply"), priority_rank: urgent } },
    agentListRow("triage"),
    { kind: "ask", ask: { ...issueAsk({ id: "other", priority: 3 }), priority_rank: urgent } },
  ];
  const { shown } = tableRows(rows, "none", "priority-rank");
  expect(shown.map(rowKey)).toEqual(["triage", "reply", "other", "old"]);
  const { bands } = tableRows(
    [...rows, ask({ id: "deferred", snoozed_until: "2026-10-13T00:00:00Z" })],
    "priority-rank"
  );
  expect(bands.map((band) => [band.label, band.rows.map(rowKey)])).toEqual([
    ["No priority", ["triage"]],
    ["Same title", ["reply", "other"]],
    ["Same title", ["old"]],
    ["Snoozed", ["deferred"]],
  ]);
});

test("grouping bands by the chosen field, each field in its own order", () => {
  const rows = [
    ask({ id: "p2", priority: 2 }),
    ask({ id: "none", priority: null }),
    ask({ id: "p0", priority: 0 }),
  ];
  expect(keysOf(rows, "priority")).toEqual(["P0", "P2", "none"]);

  const typed = [
    agentListRow("agent"),
    thread({ thread_id: "message", kind: "message" }),
    ask({ id: "question" }),
    thread({ thread_id: "approval-thread", kind: "ask", ask_type: "approval" }),
    ask({ id: "approval", kind: "approval" }),
    thread({ thread_id: "comment", kind: "comment" }),
    thread({ thread_id: "decision-thread", kind: "ask", ask_type: "decision" }),
    thread({ thread_id: "question-thread", kind: "ask", ask_type: "question" }),
  ];
  const { bands } = tableRows(typed, "type");
  expect(bands.map(({ key, label, rows }) => [key, label, rows.map(rowKey)])).toEqual([
    ["question", "Questions", ["question-thread", "question"]],
    ["decision", "Decisions", ["decision-thread"]],
    ["approval", "Approvals", ["approval-thread", "approval"]],
    ["reply", "Threads", ["agent", "comment", "message"]],
  ]);
  expect(
    ["question", "decision", "approval", "reply"].map((type) => dimensionValueLabel("type", type))
  ).toEqual(["Question", "Decision", "Approval", "Threads"]);

  const projects = [
    ask({
      id: "ops",
      issue: { assignee: "alice", key: "OPS-1", title: "Ops" },
      issue_key: "OPS-1",
    }),
    ask({ id: "core", issue_key: "CORE-1" }),
    ask({ id: "unowned", issue: undefined, issue_key: null }),
  ];
  expect(keysOf(projects, "project")).toEqual(["CORE", "OPS", "none"]);
});

test.each(["ask", "reply"] as const)(
  "Inbox groups an inherited P0 %s with the own P0 rows",
  (kind) => {
    const inherited = { resolved_priority: 0, priority_from: "ACME-1" } as const;
    const ownP0 = { priority: 0, resolved_priority: 0, priority_from: null } as const;
    const control = ask({ ...ownP0, id: "own-p0", issue_key: "ACME-1" });
    const row =
      kind === "ask"
        ? ask({ ...inherited, id: "inherited", issue_key: "ACME-2", priority: null })
        : thread({
            ...inherited,
            thread_id: "inherited",
            issue: { key: "ACME-2", title: "Child" },
          });
    const p0 = tableRows([control, row], "priority").bands.find(
      ({ key }) => key === "P0"
    );
    expect(p0?.rows.map(rowKey), `Inbox P0 band including its inherited ${kind}`).toEqual([
      "inherited",
      "own-p0",
    ]);
  }
);

test("Waiting on bands by whose turn it is, and a thread waits on the reader", () => {
  const rows = [
    ask({ id: "agent", waiting_on: "agent" }),
    thread({ thread_id: "t1" }),
    ask({ id: "human", waiting_on: "human" }),
  ];
  const { bands } = tableRows(rows, "waiting-on");
  expect(bands.map(({ key, label }) => [key, label])).toEqual([
    ["human", "Waiting on you"],
    ["agent", "Waiting on agents"],
  ]);
  expect(bands[0]?.rows.map(rowKey)).toEqual(["t1", "human"]);
});

test("None is one unheaded band, and a snoozed ask folds into Snoozed under every grouping", () => {
  const rows = [
    ask({ id: "open" }),
    ask({ id: "deferred", snoozed_until: "2026-10-13T00:00:00Z" }),
    thread({ thread_id: "t1" }),
  ];
  for (const by of ["none", "priority", "waiting-on", "type"] as const) {
    const { bands } = tableRows(rows, by);
    const later = bands.at(-1);
    expect(later?.key).toBe("later");
    expect(later?.label).toBe("Snoozed");
    expect(later?.rows.map(rowKey)).toEqual(["deferred"]);
  }
  const ungrouped = tableRows(rows, "none").bands;
  expect(ungrouped[0]?.key).toBe("all");
  expect(ungrouped[0]?.label).toBeUndefined();
  expect(ungrouped[0]?.rows.map(rowKey)).toEqual(["t1", "open"]);
  const returned = tableRows([
    ask({ id: "back", snoozed_until: "2026-10-11T00:00:00Z" }),
  ], "none").bands;
  expect(returned.map(({ key }) => key)).toEqual(["all"]);
});

test("a field's counts are taken under the other fields' filters, not its own", () => {
  const rows = [
    ask({ id: "a", priority: 0, urgency: "blocking" }),
    ask({ id: "b", priority: 1, urgency: "blocking" }),
    ask({ id: "c", priority: 1, urgency: "low" }),
  ];
  const chosen = { priority: ["P1"] };
  const counts = filterCounts(
    rows,
    "urgency",
    (row) => inFieldFilter(row, "priority", chosen.priority, viewer),
    viewer
  );
  expect(counts.get("blocking")).toBe(1);
  expect(counts.get("low")).toBe(1);
});

test("a Type count counts an ask's thread under its ask's type, beside the open asks of that type", () => {
  const rows = [
    ask({ id: "open-question" }),
    thread({ thread_id: "answered-question", kind: "ask", ask_type: "question" }),
    thread({ thread_id: "reviewed-spec", kind: "ask", ask_type: "approval" }),
    thread({ thread_id: "comment", kind: "comment" }),
    agentListRow("agent"),
  ];
  const counts = filterCounts(rows, "type", () => true, viewer);
  expect(Object.fromEntries(counts)).toEqual({
    approval: 1,
    reply: 2,
    question: 2,
  });
});
