import { expect, test } from "bun:test";

import type { InboxRow, MyAnswerRow, MyReplyThreadRow } from "../../api/types";
import { agentRow, replyRow } from "../threads/replies-fixture";
import {
  dimensionValue,
  dimensionValueLabel,
  filterCounts,
  group,
  inFieldFilter,
  sortRows,
} from "./grouping";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";
import { inAssigneeFilter } from "./sections";

const viewer = "alice";
const titles = { agent: "Waiting on agents", human: "Waiting on you", later: "Later" };
/** Every test here reads the clock once, so a snooze is either ahead of it or behind it. */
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

const keysOf = (rows: readonly InboxListRow[], by: Parameters<typeof group>[1]) =>
  group(rows, by, { now, titles, viewer }).map(({ key }) => key);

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
  expect(dimensionValue(agentThread, "type", viewer)).toBe("agent");
  expect(dimensionValue(agentThread, "project", viewer)).toBe("none");
  // Every thread is the reader's own, so the Assignee field puts them all under the reader.
  expect(dimensionValue(agentThread, "assignee", viewer)).toBe("alice");
});

test("a sort puts its field first, none last, and orders a tie newest first", () => {
  const p0 = ask({ created_at: "2026-10-01T00:00:00Z", id: "p0", priority: 0 });
  const p2old = ask({ created_at: "2026-10-02T00:00:00Z", id: "p2-old", priority: 2 });
  const p2new = ask({ created_at: "2026-10-03T00:00:00Z", id: "p2-new", priority: 2 });
  const none = ask({ created_at: "2026-10-09T00:00:00Z", id: "none", priority: null });

  expect(sortRows([none, p2old, p0, p2new], "priority", viewer).map((row) => rowKey(row))).toEqual([
    "p0",
    "p2-new",
    "p2-old",
    "none",
  ]);
  // `newest` is the last write in each row, whatever its priority.
  expect(sortRows([p0, p2old, none, p2new], "newest", viewer).map((row) => rowKey(row))).toEqual([
    "none",
    "p2-new",
    "p2-old",
    "p0",
  ]);
});

function rowKey(row: InboxListRow): string {
  if (row.kind === "answered") return row.answered.id;
  return row.kind === "ask" ? row.ask.id : row.thread.thread_id;
}

test("grouping bands by the chosen field, each field in its own order", () => {
  const rows = [
    ask({ id: "p2", priority: 2 }),
    ask({ id: "none", priority: null }),
    ask({ id: "p0", priority: 0 }),
  ];
  expect(keysOf(rows, "priority")).toEqual(["P0", "P2", "none"]);

  // A thread row takes the type of the item its thread starts from, so an answered question's
  // thread bands with the questions, and a comment thread and a message thread band apart.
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
  const bands = group(typed, "type", { now, titles, viewer });
  expect(bands.map(({ key, label, rows }) => [key, label, rows.map(rowKey)])).toEqual([
    ["question", "Questions", ["question", "question-thread"]],
    ["decision", "Decisions", ["decision-thread"]],
    ["approval", "Approvals", ["approval-thread", "approval"]],
    ["comment", "Comments", ["comment"]],
    ["message", "Messages", ["message"]],
    ["agent", "Agent messages", ["agent"]],
  ]);
  expect(
    ["question", "decision", "approval", "comment", "message", "agent"].map((type) =>
      dimensionValueLabel("type", type)
    )
  ).toEqual(["Question", "Decision", "Approval", "Comment", "Message", "Agent message"]);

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
    const p0 = group([control, row], "priority", { now, titles, viewer }).find(
      ({ key }) => key === "P0"
    );
    expect(p0?.rows.map(rowKey), `Inbox P0 band including its inherited ${kind}`).toEqual([
      "own-p0",
      "inherited",
    ]);
  }
);

test("Waiting on bands by whose turn it is, and a thread waits on the reader", () => {
  const rows = [
    ask({ id: "agent", waiting_on: "agent" }),
    thread({ thread_id: "t1" }),
    ask({ id: "human", waiting_on: "human" }),
  ];
  const bands = group(rows, "waiting-on", { now, titles, viewer });
  expect(bands.map(({ key, label }) => [key, label])).toEqual([
    ["human", "Waiting on you"],
    ["agent", "Waiting on agents"],
  ]);
  expect(bands[0]?.rows.map(rowKey)).toEqual(["t1", "human"]);
});

test("None is one unheaded band, and a snoozed ask folds into Later under every grouping", () => {
  const rows = [
    ask({ id: "open" }),
    ask({ id: "deferred", snoozed_until: "2026-10-13T00:00:00Z" }),
    thread({ thread_id: "t1" }),
  ];
  for (const by of ["none", "priority", "waiting-on", "type"] as const) {
    const bands = group(rows, by, { now, titles, viewer });
    const later = bands.at(-1);
    expect(later?.key).toBe("later");
    expect(later?.label).toBe("Later");
    expect(later?.rows.map(rowKey)).toEqual(["deferred"]);
  }
  const ungrouped = group(rows, "none", { now, titles, viewer });
  expect(ungrouped[0]?.key).toBe("all");
  expect(ungrouped[0]?.label).toBeUndefined();
  expect(ungrouped[0]?.rows.map(rowKey)).toEqual(["open", "t1"]);
  // A snooze whose moment has passed is an ordinary row again.
  const returned = group([ask({ id: "back", snoozed_until: "2026-10-11T00:00:00Z" })], "none", {
    now,
    titles,
    viewer,
  });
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
  // Only the P1 rows are counted, and both urgencies of them are, so neither reads 0.
  expect(counts.get("blocking")).toBe(1);
  expect(counts.get("low")).toBe(1);
});

/** An ask the reader answered, as a row of Done, waiting on `waitsOn` now. */
function answered(id: string, waitsOn: string): InboxListRow {
  const entry: MyAnswerRow = {
    ask_id: id,
    ask_kind: "question",
    ask_state: "answered",
    at: "2026-10-12T00:00:00Z",
    current: true,
    edited_at: null,
    kind: "answer",
    owner: { issue: { key: "CORE-1", title: "Release train" } },
    question: "Ship it?",
    ref: `/issues/CORE-1/asks/${id}`,
    waiting_on_person: waitsOn,
  };
  return { answered: { entries: [entry], id, listed: undefined }, kind: "answered" };
}

// The panels design v5, 6.8: in Done an answered ask counts as the reader's own for the Assignee
// filter, as a thread does, so the default "You" keeps every ask the reader answered, whoever it
// waits on now; another person picked still narrows it by the person it waits on.
test("an answered ask is the reader's own for the Assignee filter, and another person picked narrows it by whom it waits on", () => {
  const rows = [answered("waits-on-me", viewer), answered("waits-on-bob", "bob")];
  const kept = (selection: readonly string[]) =>
    rows.filter((row) => inAssigneeFilter(row, selection, viewer)).map(rowId);
  expect(kept([viewer])).toEqual(["waits-on-me", "waits-on-bob"]);
  expect(kept(["bob"])).toEqual(["waits-on-bob"]);
  expect(kept(["carol"])).toEqual([]);
  expect(kept(["unassigned"])).toEqual([]);
  // The field's counts say what each pick would keep: the reader's own both, bob's the one.
  const counts = filterCounts(rows, "assignee", () => true, viewer);
  expect(counts.get(viewer)).toBe(2);
  expect(counts.get("bob")).toBe(1);
  expect(counts.get("carol")).toBeUndefined();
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
    agent: 1,
    approval: 1,
    comment: 1,
    question: 2,
  });
});
