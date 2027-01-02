import { expect, test } from "bun:test";
import type { HandoffSummary, MyReplyThreadRow } from "@legion/contracts";
import type { AskThreadPage } from "../../api/read-shapes";
import { rowId, rowLastActivityAt } from "../inbox/list-row";
import asksThreadBody from "../issue-page/threads/fixtures/asks-thread.json";
import { type HandoffRow, type ThreadsRow, threadsRowId } from "./handoff-rows";
import { issueAskRow } from "./issue-thread-rows";
import { shownThreads, type ThreadsView, threadsSearch, threadsViewOf } from "./threads-view";

const ISSUE = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Threads of one issue",
};
const ASKS = (asksThreadBody as unknown as AskThreadPage).threads ?? [];
const VIEW: ThreadsView = { filters: {}, q: "", section: "all", sort: "newest" };

function thread(id: string, subject: string): MyReplyThreadRow {
  return {
    issue: ISSUE,
    kind: "comment",
    priority_from: null,
    read_through: "2026-11-26T11:38:06Z",
    ref: `/issues/CORE-1/comments/${id}`,
    reply: {
      author: { id: "alice", kind: "user" },
      created_at: "2026-11-26T11:38:06Z",
      first_line: subject,
      id,
      kind: "reply",
    },
    resolved_priority: null,
    subject,
    thread_id: id,
    unread: false,
    unread_count: 0,
    version: 0,
  };
}

function ask(index: number, urgency: string, question: string) {
  const row = ASKS[index];
  if (row === undefined) throw new Error(`the recorded page holds no ask ${index}`);
  return { ask: issueAskRow(ISSUE, { ...row, question, urgency }), kind: "ask" as const };
}

const ROWS = [
  { kind: "thread" as const, thread: thread("comment-1", "The retry budget is too small.") },
  ask(0, "low", "Keep the old budget for a week?"),
  ask(1, "blocking", "Ship the retry budget today?"),
  { kind: "thread" as const, thread: thread("comment-2", "The mirror needs its own clock.") },
  ask(2, "high", "Which clock does the mirror read?"),
];

const CLOSED = new Set([rowId(ROWS[1]), rowId(ROWS[3])]);

function ids(view: ThreadsView, rows: readonly ThreadsRow[] = ROWS): string[] {
  return shownThreads(
    rows,
    view,
    "alice",
    (row) => row.kind === "handoff" || CLOSED.has(rowId(row)),
    rowLastActivityAt
  ).map(threadsRowId);
}

test("the address holds the search, the section, the order and each filter, and the defaults leave it", () => {
  const view: ThreadsView = {
    filters: { state: ["closed"], type: ["question", "reply"], urgency: ["blocking"] },
    q: "retry budget",
    section: "waiting",
    sort: "urgency",
  };
  const search = threadsSearch("?threads=1", view);

  expect(new URLSearchParams(search).get("threads")).toBe("1");
  expect(threadsViewOf(search)).toEqual(view);
  expect(threadsSearch("?threads=1", VIEW)).toBe("?threads=1");
  expect(threadsViewOf("?threads=1")).toEqual(VIEW);
});

test("the address keeps no section, order or filter value the view does not know", () => {
  expect(
    threadsViewOf("?section=done&sort=project&state=open,done&type=reply,story&urgency=high")
  ).toEqual({
    filters: { state: ["open"], type: ["reply"], urgency: ["high"] },
    q: "",
    section: "all",
    sort: "newest",
  });
});

test("newest keeps the order the reads merged, and the search keeps the rows with every word", () => {
  expect(ids(VIEW)).toEqual(ROWS.map(rowId));
  expect(ids({ ...VIEW, q: "retry BUDGET" })).toEqual([rowId(ROWS[0]), rowId(ROWS[2])]);
});

test("the Type and Urgency filters keep the rows of the chosen values", () => {
  expect(ids({ ...VIEW, filters: { type: ["reply"] } })).toEqual([rowId(ROWS[0]), rowId(ROWS[3])]);
  expect(ids({ ...VIEW, filters: { type: ["question"], urgency: ["blocking", "high"] } })).toEqual([
    rowId(ROWS[2]),
    rowId(ROWS[4]),
  ]);
});

test("Urgency puts the most urgent asks first and the rows with no urgency last", () => {
  const order = ids({ ...VIEW, sort: "urgency" });
  expect(order.slice(0, 3)).toEqual([rowId(ROWS[2]), rowId(ROWS[4]), rowId(ROWS[1])]);
  expect(new Set(order.slice(3))).toEqual(new Set([rowId(ROWS[0]), rowId(ROWS[3])]));
});

test("the State filter keeps the open rows or the closed ones, as the rows say they are", () => {
  expect(ids({ ...VIEW, filters: { state: ["closed"] } })).toEqual([
    rowId(ROWS[1]),
    rowId(ROWS[3]),
  ]);
  expect(ids({ ...VIEW, filters: { state: ["open"] } })).toEqual([
    rowId(ROWS[0]),
    rowId(ROWS[2]),
    rowId(ROWS[4]),
  ]);
  expect(ids({ ...VIEW, filters: { state: ["open", "closed"] } })).toEqual(ROWS.map(rowId));
});

test("Urgency sort puts the thread written in last first among asks of one urgency", () => {
  const quiet = ask(0, "high", "Keep the old budget for a week?");
  const active = ask(1, "high", "Ship the retry budget today?");
  const rows = [
    { ...quiet, ask: { ...quiet.ask, created_at: "2026-11-20T00:00:00Z", last_reply: null } },
    { ...active, ask: { ...active.ask, created_at: "2026-11-01T00:00:00Z", last_reply: null } },
  ];
  const at = new Map([
    [rowId(rows[0]), "2026-11-21T12:00:00Z"],
    [rowId(rows[1]), "2026-11-26T12:00:00Z"],
  ]);
  const sorted = shownThreads(
    rows,
    { ...VIEW, sort: "urgency" },
    "alice",
    () => false,
    (row) => at.get(rowId(row)) ?? ""
  ).map(threadsRowId);

  expect(sorted).toEqual([rowId(rows[1]), rowId(rows[0])]);
});

test("a row whose own record is known is filtered, counted as closed and sorted by that record", () => {
  const known = ask(1, "blocking", "Ship the retry budget today?");
  const row = {
    kind: "thread" as const,
    thread: thread(known.ask.id, "Ship the retry budget today?"),
  };
  const facts = new Map([[rowId(row), { ...known, ask: { ...known.ask, state: "answered" } }]]);
  const shown = (view: ThreadsView) =>
    shownThreads(
      [ROWS[0], row],
      view,
      "alice",
      (one) => one.kind === "ask" && one.ask.state !== "open",
      rowLastActivityAt,
      (one) => facts.get(rowId(one)) ?? one
    ).map(threadsRowId);

  expect(shown({ ...VIEW, filters: { urgency: ["blocking"] } })).toEqual([rowId(row)]);
  expect(shown({ ...VIEW, filters: { state: ["closed"] } })).toEqual([rowId(row)]);
  expect(shown({ ...VIEW, sort: "urgency" })).toEqual([rowId(row), rowId(ROWS[0])]);
});

test("a handoff shows under no Type or Urgency filter, counts as Closed, is found by its words, and follows the posts in a sort", () => {
  const handoff: HandoffSummary = {
    author: { id: "e2e-implementer", kind: "session", origin: { session_title: "Implementer" } },
    created_at: "2026-11-26T12:00:00Z",
    id: "handoff-1",
    issue_key: ISSUE.key,
    phase: "implement",
    version: 2,
  };
  const row: HandoffRow = { handoff, kind: "handoff" };
  const rows: readonly ThreadsRow[] = [row, ...ROWS];
  const id = threadsRowId(row);

  expect(ids(VIEW, rows)).toEqual([id, ...ROWS.map(rowId)]);
  expect(ids({ ...VIEW, filters: { type: ["reply"] } }, rows)).not.toContain(id);
  expect(ids({ ...VIEW, filters: { urgency: ["high"] } }, rows)).not.toContain(id);
  expect(ids({ ...VIEW, filters: { state: ["closed"] } }, rows)).toContain(id);
  expect(ids({ ...VIEW, filters: { state: ["open"] } }, rows)).not.toContain(id);
  expect(ids({ ...VIEW, q: "implementer HANDOFF version" }, rows)).toEqual([id]);
  expect(ids({ ...VIEW, sort: "urgency" }, rows).at(-1)).toBe(id);
  expect(ids({ ...VIEW, sort: "type" }, rows).at(-1)).toBe(id);
});

test("search finds a handoff by its phase as written, its author's id, its session's title and its owner, each alone", () => {
  const handoff: HandoffSummary = {
    author: {
      id: "e2e-builder",
      kind: "session",
      origin: { session_title: "Night shift" },
      owner: "fleet-owner",
    },
    created_at: "2026-11-26T12:00:00Z",
    id: "handoff-2",
    issue_key: ISSUE.key,
    phase: "plan-review",
    version: 3,
  };
  const row: HandoffRow = { handoff, kind: "handoff" };
  const rows: readonly ThreadsRow[] = [row, ...ROWS];
  const id = threadsRowId(row);

  for (const q of ["plan-review", "e2e-builder", "night shift", "fleet-owner"]) {
    expect(ids({ ...VIEW, q }, rows), q).toEqual([id]);
  }
  expect(ids({ ...VIEW, q: "day shift" }, rows)).toEqual([]);
});
