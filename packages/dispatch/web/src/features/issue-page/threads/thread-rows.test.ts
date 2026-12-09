import { expect, test } from "bun:test";
import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";

import type { Actor, CommentWithTrees, MyRepliesResponse, UserState } from "../../../api/types";
import commentsInBody from "./fixtures/comments-in.json";
import eventsBody from "./fixtures/events.json";
import meStateBody from "./fixtures/me-state.json";
import repliesUnreadBody from "./fixtures/replies-unread.json";
import { type MarkReads, recordMark, recordUnread } from "./thread-marks";
import { mergeThreads } from "./thread-merge";
import { threadRecords } from "./thread-records";
import { threadRow } from "./thread-row";

/**
 * A page row in its rows' form (`replies=row`, dispatch://INFRA-6935 S9): the thread's newest five
 * replies alone, with `reply_count` and `authors`. Its record counts the replies it does not hold
 * (`earlier`), names every author of the thread, keeps Mine's and With's rows by them, and its mark
 * says "N+" where a reply older than those it holds can be unread. A row without the form is read
 * as it always was.
 */

const BASE = (commentsInBody as unknown as CommentThreadPage).threads?.[0];
if (BASE === undefined) throw new Error("The comment page of the fixtures holds no thread.");

const ALICE: Actor = { id: "alice", kind: "user" };
const BOB: Actor = { id: "bob", kind: "user" };
const CAROL: Actor = { id: "carol", kind: "user" };
const PLANNER: Actor = { id: "planner-session", kind: "session" };

/** The time of the thread's `n`th entry, a second after the one before. */
function at(n: number): string {
  return new Date(Date.UTC(2026, 0, 1, 0, 0, n)).toISOString();
}

/** The `n`th reply of the thread, by `author`, with no quote. */
function reply(n: number, author: Actor): CommentWithTrees {
  return {
    ...(BASE as CommentThreadRow).comment,
    anchor: null,
    answers: (BASE as CommentThreadRow).comment.id,
    author,
    body: `Reply ${n}.`,
    created_at: at(n),
    id: `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`,
    reply_block: null,
    reply_to: (BASE as CommentThreadRow).comment.id,
  };
}

const ROOT: CommentWithTrees = { ...BASE.comment, author: ALICE, created_at: at(0) };
/** The newest five of 857 replies; carol wrote only replies the row does not hold. */
const NEWEST = [853, 854, 855, 856, 857].map((n) => reply(n, n % 2 === 0 ? BOB : PLANNER));
const ROW: CommentThreadRow = {
  authors: [ALICE, CAROL, BOB, PLANNER],
  comment: ROOT,
  last_activity_at: at(857),
  replies: NEWEST,
  reply_count: 857,
};
const NAMES = { author: (actor: Actor) => actor.id, project: "PDFD720CB" };

test("a row in its rows' form gives a record that counts the replies it does not hold and names every author", () => {
  const [record, ...rest] = threadRecords(ROW);
  expect(rest).toEqual([]);
  expect(record?.replies.map((one) => one.id)).toEqual(NEWEST.map((one) => one.id));
  expect(record?.earlier).toBe(852);
  expect(record?.authors.map((actor) => `${actor.kind}:${actor.id}`)).toEqual([
    "user:alice",
    "user:carol",
    "user:bob",
    "session:planner-session",
  ]);
  // The people among them are the thread's writers, carol among them.
  expect(record?.threadWriters.map((actor) => actor.id)).toEqual(["alice", "carol", "bob"]);
  if (record === undefined) throw new Error("The row gave no record.");
  const text = threadRow(record, NAMES);
  expect(text.replies).toBe(857);
  expect(text.people).toEqual(["alice", "carol", "bob", "planner-session"]);
});

test("S9 keeps a first author's stored identity when the compact authors list omits its origin", () => {
  const planner: Actor = {
    ...PLANNER,
    origin: { session_title: "Planner (threads)" },
  };
  const [record] = threadRecords({
    ...ROW,
    authors: [PLANNER, ALICE, CAROL, BOB],
    comment: { ...ROOT, author: planner },
  });
  expect(record?.authors[0]).toEqual(planner);
  expect(record?.authors.map((actor) => actor.id)).toEqual([
    PLANNER.id,
    ALICE.id,
    CAROL.id,
    BOB.id,
  ]);
});

test("a row without the form is read as it always was: every reply it holds, no reply before them", () => {
  const { authors: _authors, reply_count: _count, ...whole } = ROW;
  const [record] = threadRecords(whole);
  expect(record?.earlier).toBe(0);
  expect(record?.authors.map((actor) => actor.id)).toEqual(["alice", "planner-session", "bob"]);
  if (record === undefined) throw new Error("The row gave no record.");
  expect(threadRow(record, NAMES).replies).toBe(5);
});

test("Mine and With keep a row by every author it names, a reply the row does not hold among them", () => {
  const routes = [[{ before: null, remaining: 0, threads: [ROW] }]];
  expect(mergeThreads({ mine: "carol", routes, shown: 20 }).rows.map((one) => one.id)).toEqual([
    ROOT.id,
  ]);
  expect(mergeThreads({ person: "Carol", routes, shown: 20 }).count).toBe(1);
  expect(mergeThreads({ mine: "dave", routes, shown: 20 }).count).toBe(0);
});

/** What the marks read for carol, who wrote in the thread, with her read mark at `through`. */
function readsAt(through: string): MarkReads {
  const replies = repliesUnreadBody as unknown as MyRepliesResponse;
  const [row] = replies.rows ?? [];
  if (row === undefined) throw new Error("The unread threads of the fixtures hold no row.");
  return {
    events: {
      pageParams: [null],
      pages: [eventsBody as unknown as MarkReads["events"]["pages"][0]],
    },
    issueKey: "PDFD720CB-1",
    issueOpen: true,
    reader: "carol",
    replies: {
      ...replies,
      rows: [{ ...row, read_through: through, thread_id: ROOT.id, unread: true }],
    },
    state: meStateBody as unknown as UserState,
  };
}

test("a row's mark says N+ where the oldest reply it holds is unread, since one before it can be too", () => {
  const [record] = threadRecords(ROW);
  if (record === undefined) throw new Error("The row gave no record.");
  // Every reply the row holds is past carol's mark, and so may be one it does not hold.
  expect(recordMark(record, readsAt(at(100)))).toBe("5+");
  expect(recordUnread(record, readsAt(at(100))).size).toBe(5);
  // Her mark stands among the replies the row holds: those before it are read, and so is every
  // reply older than them.
  expect(recordMark(record, readsAt(at(855)))).toBe("2");
});
