import { expect, test } from "bun:test";
import type {
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  MessageThreadPage,
  MyReplyRow,
} from "@legion/contracts";

import type { IssueCheckIn } from "../../api/client";
import { compareTimestamps } from "../../lib/timestamps";
import { issuePriority } from "../issue/issue-priority";
import asksThreadBody from "../issue-page/threads/fixtures/asks-thread.json";
import commentsInBody from "../issue-page/threads/fixtures/comments-in.json";
import commentsInBeforeBody from "../issue-page/threads/fixtures/comments-in-before.json";
import messagesInBody from "../issue-page/threads/fixtures/messages-in.json";
import {
  type AskSource,
  firstLine,
  type IssueOfThreads,
  type IssueThreadSource,
  type IssueThreadStream,
  issueAskRow,
  issueThreadRow,
  mergeIssueThreads,
} from "./issue-thread-rows";

const COMMENTS = commentsInBody as unknown as CommentThreadPage;
const COMMENTS_NEXT = commentsInBeforeBody as unknown as CommentThreadPage;
const MESSAGES = messagesInBody as unknown as MessageThreadPage;
const ASKS = asksThreadBody as unknown as AskThreadPage;
const ISSUE = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Threads of one issue",
};
const NO_MARKS: ReadonlyMap<string, MyReplyRow> = new Map();

function commentSources(page: CommentThreadPage): IssueThreadSource[] {
  return (page.threads ?? []).map((row) => ({ kind: "comment", row }));
}

function streams(comments: readonly CommentThreadPage[], more: boolean): IssueThreadStream[] {
  return [
    { more, sources: comments.flatMap(commentSources) },
    {
      more: false,
      sources: (MESSAGES.threads ?? []).map((row) => ({ kind: "message", row })),
    },
    {
      more: false,
      sources: (ASKS.threads ?? []).map((row) => ({ kind: "ask", row: row as AskSource })),
    },
  ];
}

test("a thread's first line is its first line with words", () => {
  expect(firstLine("\n  \n  Ship it?\nThen more.")).toBe("Ship it?");
  expect(firstLine("")).toBe("");
});

test("a comment thread becomes the Inbox's row of that thread on its issue", () => {
  const source = COMMENTS.threads?.[0];
  if (source === undefined) throw new Error("the recorded page holds no thread");
  const row = issueThreadRow(ISSUE, { kind: "comment", row: source });
  expect(row).toMatchObject({
    issue: { key: ISSUE.key, title: ISSUE.title },
    kind: "comment",
    read_through: source.last_activity_at,
    ref: `/issues/CORE-1/comments/${source.comment.id}`,
    subject: firstLine(source.comment.body),
    thread_id: source.comment.id,
    unread: false,
    unread_count: 0,
  });
  expect(row.reply.created_at).toBe(source.last_activity_at);
  expect(row.anchor).toBeUndefined();
});

test("each row of an issue carries the issue's own and inherited priority", () => {
  const comment = COMMENTS.threads?.[0];
  const ask = ASKS.threads?.[0] as AskThreadRow | undefined;
  if (comment === undefined || ask === undefined) throw new Error("the recorded pages hold none");
  const inherited = { ...ISSUE, priority_from: "CORE-9", resolved_priority: 1 };
  const own = { ...ISSUE, priority: 0 as const };
  const rowsOf = (issue: IssueOfThreads) => [
    issueThreadRow(issue, { kind: "comment", row: comment }),
    issueThreadRow(issue, { kind: "ask", row: ask as AskSource }),
    issueAskRow(issue, ask),
  ];
  for (const row of rowsOf(inherited)) {
    expect(issuePriority(row)).toEqual({ from: "CORE-9", level: 1, own: null });
  }
  for (const row of rowsOf(own)) expect(issuePriority(row)).toMatchObject({ level: 0, own: 0 });
});

test("a thread's row names its newest reply, and a thread with none names its root", () => {
  const replied = COMMENTS_NEXT.threads?.find((thread) => (thread.replies ?? []).length > 0);
  if (replied === undefined) throw new Error("the recorded page holds no thread with a reply");
  const newest = (replied.replies ?? []).reduce((one, two) =>
    compareTimestamps(one.created_at, two.created_at) >= 0 ? one : two
  );
  const row = issueThreadRow(ISSUE, { kind: "comment", row: replied });
  expect(row.reply.id).toBe(newest.id);
  expect(row.reply.first_line).toBe(firstLine(newest.body));
  const bare = issueThreadRow(ISSUE, { kind: "comment", row: { ...replied, replies: [] } });
  expect(bare.reply.id).toBe(replied.comment.id);
});

test("an ask's row is an ask row of its type, a question unless it is an approval or a decision", () => {
  const ask = ASKS.threads?.[0] as AskSource | undefined;
  if (ask === undefined) throw new Error("the recorded page holds no ask");
  expect(issueThreadRow(ISSUE, { kind: "ask", row: ask })).toMatchObject({
    ask_type: "question",
    kind: "ask",
    ref: `/issues/CORE-1/asks/${ask.id}`,
    thread_id: ask.id,
  });
  const approval = { ...ask, approval: {} } as AskSource;
  expect(issueThreadRow(ISSUE, { kind: "ask", row: approval }).ask_type).toBe("approval");
  const decision = {
    ...ask,
    block_artifact: { id: "doc-1" },
    block_id: "b1",
  } as unknown as AskSource;
  expect(issueThreadRow(ISSUE, { kind: "ask", row: decision }).ask_type).toBe("decision");
});

test("the three reads, all read to their end, make one list of every thread, the newest first", () => {
  const merged = mergeIssueThreads(ISSUE, streams([COMMENTS, COMMENTS_NEXT], false), NO_MARKS);
  const all = [
    ...(COMMENTS.threads ?? []),
    ...(COMMENTS_NEXT.threads ?? []),
    ...(MESSAGES.threads ?? []),
    ...(ASKS.threads ?? []),
  ];
  expect(merged.rows).toHaveLength(all.length);
  expect(merged.next).toEqual([]);
  const kinds = new Set(merged.rows.map((row) => row.kind));
  expect([...kinds].sort()).toEqual(["ask", "comment", "message"]);
  const at = merged.rows.map((row) => row.reply.created_at);
  expect(at).toEqual([...at].sort((one, two) => compareTimestamps(two, one)));
});

test("while a read has more, no thread older than its oldest read one is drawn, and Show more reads that one next", () => {
  const merged = mergeIssueThreads(ISSUE, streams([COMMENTS], true), NO_MARKS);
  const oldest = COMMENTS.threads?.at(-1)?.last_activity_at;
  if (oldest === undefined) throw new Error("the recorded page holds no thread");
  expect(merged.next).toEqual([0]);
  expect(merged.rows.length).toBeGreaterThan(0);
  for (const row of merged.rows) {
    expect(compareTimestamps(row.reply.created_at, oldest)).toBeGreaterThanOrEqual(0);
  }
  const held = [...(MESSAGES.threads ?? []), ...(ASKS.threads ?? [])].filter(
    (thread) => compareTimestamps(thread.last_activity_at, oldest) < 0
  );
  expect(held.length).toBeGreaterThan(0);
  const read = mergeIssueThreads(ISSUE, streams([COMMENTS, COMMENTS_NEXT], false), NO_MARKS);
  expect(read.rows.length).toBe(
    merged.rows.length + held.length + (COMMENTS_NEXT.threads ?? []).length
  );
});

test("the reader's own row of a thread, with its read state, stands in for the built one", () => {
  const source = COMMENTS.threads?.[0];
  if (source === undefined) throw new Error("the recorded page holds no thread");
  const built = issueThreadRow(ISSUE, { kind: "comment", row: source });
  const mark: MyReplyRow = { ...built, unread: true, unread_count: 2 };
  const merged = mergeIssueThreads(
    ISSUE,
    streams([COMMENTS], true),
    new Map([[built.thread_id, mark]])
  );
  expect(merged.rows[0]).toEqual(mark);
  expect(merged.rows.filter((row) => row.unread)).toEqual([mark]);
});

test("the reader's own row of a thread shows the issue's priority of now, not the one its read held", () => {
  const source = COMMENTS.threads?.[0];
  if (source === undefined) throw new Error("the recorded page holds no thread");
  const built = issueThreadRow({ ...ISSUE, priority: 3 }, { kind: "comment", row: source });
  const merged = mergeIssueThreads(
    { ...ISSUE, priority: 1 },
    streams([COMMENTS], true),
    new Map([[built.thread_id, { ...built, unread: true }]])
  );
  expect(issuePriority(merged.rows[0] as MyReplyRow)).toMatchObject({ level: 1, own: 1 });
});

test("a thread read twice is drawn once", () => {
  const twice = streams([COMMENTS, COMMENTS], false);
  const once = mergeIssueThreads(ISSUE, streams([COMMENTS], false), NO_MARKS);
  expect(mergeIssueThreads(ISSUE, twice, NO_MARKS).rows).toHaveLength(once.rows.length);
});

function checkInOn(thread: string): IssueCheckIn {
  return {
    id: "check-in-1",
    interval_hours: 2,
    mark: { kind: "paused", since: null },
    next_due_at: null,
    now: "2026-12-30T10:00:00Z",
    owner: "alice",
    prompt: "Report on the release here.",
    session_id: "session-1",
    session_title: "Release bot",
    state: "paused",
    thread_id: thread,
  };
}

const ROW_MARK: NonNullable<MyReplyRow["check_in"]> = {
  id: "check-in-1",
  mark: { kind: "paused", since: null },
  next_due_at: null,
  state: "paused",
};

test("the thread that holds the issue's check-in carries its mark as the Inbox's row does, and no other thread does", () => {
  const [held, other] = COMMENTS.threads ?? [];
  const ask = ASKS.threads?.[0] as AskSource | undefined;
  const message = MESSAGES.threads?.[0];
  if (held === undefined || other === undefined || ask === undefined || message === undefined) {
    throw new Error("the recorded pages hold too few threads");
  }
  const issue = { ...ISSUE, checkIn: checkInOn(held.comment.id) };
  expect(issueThreadRow(issue, { kind: "comment", row: held }).check_in).toEqual(ROW_MARK);
  expect(issueThreadRow(issue, { kind: "comment", row: other }).check_in).toBeUndefined();
  expect(issueThreadRow(issue, { kind: "ask", row: ask }).check_in).toBeUndefined();
  expect(issueThreadRow(issue, { kind: "message", row: message }).check_in).toBeUndefined();
  const merged = mergeIssueThreads(issue, streams([COMMENTS], false), NO_MARKS);
  expect(merged.rows.filter((row) => row.check_in !== undefined)).toEqual([
    expect.objectContaining({ check_in: ROW_MARK, thread_id: held.comment.id }),
  ]);
});

test("the reader's own row of a thread shows the issue's check-in of now, and its own until the issue's is read", () => {
  const [held, moved] = COMMENTS.threads ?? [];
  if (held === undefined || moved === undefined) throw new Error("the recorded page holds too few");
  const built = issueThreadRow(ISSUE, { kind: "comment", row: held });
  const marks = new Map([[built.thread_id, { ...built, check_in: ROW_MARK, unread: true }]]);
  const rowOf = (issue: IssueOfThreads) =>
    mergeIssueThreads(issue, streams([COMMENTS], false), marks).rows.find(
      (row) => row.thread_id === held.comment.id
    );
  expect(rowOf({ ...ISSUE, checkIn: checkInOn(moved.comment.id) })?.check_in).toBeUndefined();
  expect(rowOf({ ...ISSUE, checkIn: null })?.check_in).toBeUndefined();
  expect(rowOf({ ...ISSUE, checkIn: checkInOn(held.comment.id) })?.check_in).toEqual(ROW_MARK);
  expect(rowOf(ISSUE)?.check_in).toEqual(ROW_MARK);
});
