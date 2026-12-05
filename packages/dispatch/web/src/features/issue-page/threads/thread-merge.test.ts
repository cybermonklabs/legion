import { expect, test } from "bun:test";
import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import asksThreadBody from "./fixtures/asks-thread.json";
import asksThreadAuthorBody from "./fixtures/asks-thread-author.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInAuthorBody from "./fixtures/comments-in-author.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesInAuthorBody from "./fixtures/messages-in-author.json";
import { mergeThreads, type ThreadPage } from "./thread-merge";

// The pages the server answered at the head the fixtures' README names (fixtures/README.md): All's three first pages,
// the comments' second page from the first page's `before`, and Mine's three pages.
const COMMENTS = commentsInBody as unknown as CommentThreadPage;
const COMMENTS_NEXT = commentsInBeforeBody as unknown as CommentThreadPage;
const MESSAGES = messagesInBody as unknown as MessageThreadPage;
const ASKS = asksThreadBody as unknown as AskThreadPage;
const MINE = [
  [commentsInAuthorBody as unknown as CommentThreadPage],
  [messagesInAuthorBody as unknown as MessageThreadPage],
  [asksThreadAuthorBody as unknown as AskThreadPage],
];

/** Each row's record id, cut to its first eight characters, as the fixtures' README names them. */
function ids(rows: readonly { readonly id: string }[]): string[] {
  return rows.map((row) => row.id.slice(0, 8));
}

/** A copy of `page` with every time of the day `from` moved to the day `to`, so the whole route
 *  sorts before or after the others. */
function movedTo<P extends ThreadPage>(page: P, from: string, to: string): P {
  return JSON.parse(JSON.stringify(page).replaceAll(`${from}T`, `${to}T`)) as P;
}

/** All's first 20 rows, read from the times of the three first pages: the newest thread first,
 *  and the two records of the reader's message that the tester quoted together, the quoting
 *  reply's first. */
const FIRST_TWENTY = [
  "8e1d420b",
  "7410abdd",
  "c0f221c1",
  "c65da8df",
  "cec49a3a",
  "2682c0cf",
  "1a21b40d",
  "c67855ec",
  "b0510ddd",
  "c09d23a1",
  "633e68bb",
  "579a2db3",
  "d4810ebe",
  "79f8934f",
  "d182c520",
  "a0957a4d",
  "a4d1c90c",
  "78003b0e",
  "c5c32d7c",
  "5154cd97",
];

/** All's second 20 rows, once the comments' second page is read. */
const SECOND_TWENTY = [
  "70ef4db2",
  "93330881",
  "351f544c",
  "252cd1fb",
  "892af17f",
  "173f824f",
  "a10ec743",
  "e9f454f3",
  "c533b361",
  "9b02baa3",
  "c3e9d1ae",
  "751a5951",
  "ca65a00a",
  "943a1169",
  "ce7b5166",
  "f0f6f166",
  "da1e7275",
  "c67ebe80",
  "23159df2",
  "edea6cc1",
];

test("All draws the first 20 rows of its three first pages in one order, the newest thread first", () => {
  const merged = mergeThreads({ routes: [[COMMENTS], [MESSAGES], [ASKS]], shown: 20 });
  expect(ids(merged.rows)).toEqual(FIRST_TWENTY);
  expect(merged.refill).toEqual([]);
});

test("the count left is the rows read and not drawn and the threads each route's remaining counts", () => {
  // 20 comment rows, 17 message rows and 12 ask rows are read, 20 are drawn, and the comments'
  // first page says 2 threads follow it.
  const merged = mergeThreads({ routes: [[COMMENTS], [MESSAGES], [ASKS]], shown: 20 });
  expect(merged.left).toBe(49 - 20 + 2);
});

test("before the next 20, All reads again only the route with a next page whose undrawn rows are fewer than 20", () => {
  // The first 20 rows drew 7 of the comments' 20, so 13 are left on their page and its `before`
  // names a next page. The messages and the asks ended on their first pages.
  const waiting = mergeThreads({ routes: [[COMMENTS], [MESSAGES], [ASKS]], shown: 40 });
  expect(waiting.refill).toEqual([0]);
  expect(ids(waiting.rows)).toEqual(FIRST_TWENTY);
});

test("a page whose rows were drawn stays drawn, and the next 20 draw none of them again", () => {
  const second = mergeThreads({
    routes: [[COMMENTS, COMMENTS_NEXT], [MESSAGES], [ASKS]],
    shown: 40,
  });
  expect(second.refill).toEqual([]);
  expect(ids(second.rows)).toEqual([...FIRST_TWENTY, ...SECOND_TWENTY]);
  expect(new Set(ids(second.rows)).size).toBe(40);
  expect(second.left).toBe(52 - 40);
});

test("a route that ends is never read again, and the last page draws every row left", () => {
  const last = mergeThreads({
    routes: [[COMMENTS, COMMENTS_NEXT], [MESSAGES], [ASKS]],
    shown: 60,
  });
  expect(last.refill).toEqual([]);
  expect(last.left).toBe(0);
  // The post the planner quoted gives two records at its thread's place, the quoting reply's
  // first, since its own last write is the newer.
  expect(ids(last.rows.slice(40))).toEqual([
    "041f5d01",
    "6e3d5622",
    "877ddfed",
    "177aac62",
    "5a2cc2fe",
    "7335a606",
    "dbbea53e",
    "deb155b9",
    "e69b29f4",
    "dcedf166",
    "b76c1500",
    "9bffbaf4",
  ]);
});

test("three routes, one of which holds the next 20 rows alone: All reads its next page before it draws them", () => {
  // The messages moved a day later and the asks a day earlier: the messages' 17 rows and the
  // three newest comments are the first 20, and every row after them up to the asks is a
  // comment, the rest of the comments' first page and all of their second.
  const messages = movedTo(MESSAGES, "2026-12-05", "2026-12-06");
  const asks = movedTo(ASKS, "2026-12-05", "2026-12-04");
  const first = mergeThreads({ routes: [[COMMENTS], [messages], [asks]], shown: 20 });
  expect(ids(first.rows.slice(17))).toEqual(["8e1d420b", "c0f221c1", "cec49a3a"]);

  const before = mergeThreads({ routes: [[COMMENTS], [messages], [asks]], shown: 40 });
  expect(before.refill).toEqual([0]);
  expect(before.rows).toHaveLength(20);

  const after = mergeThreads({
    routes: [[COMMENTS, COMMENTS_NEXT], [messages], [asks]],
    shown: 40,
  });
  const comments = new Set(
    [...(COMMENTS.threads ?? []), ...(COMMENTS_NEXT.threads ?? [])].map((row) => row.comment.id)
  );
  const next = after.rows.slice(20);
  expect(next).toHaveLength(20);
  expect(next.every((record) => comments.has(record.thread))).toBe(true);
  expect(ids(next.slice(-3))).toEqual(["dcedf166", "b76c1500", "9bffbaf4"]);
});

test("two threads on the same last activity are drawn the larger id first", () => {
  // The planner's first question is given the reader's newest comment's time, and the newest
  // message the time of the reader's comment before it.
  const comments = COMMENTS.threads ?? [];
  const [newest, second] = comments;
  const asks = (ASKS.threads ?? []).map((row) =>
    row.id.startsWith("7410abdd")
      ? { ...row, last_activity_at: newest?.last_activity_at ?? "" }
      : row
  );
  const messages = (MESSAGES.threads ?? []).map((row) =>
    row.message.id.startsWith("c65da8df")
      ? { ...row, last_activity_at: second?.last_activity_at ?? "" }
      : row
  );
  const merged = mergeThreads({
    routes: [[COMMENTS], [{ ...MESSAGES, threads: messages }], [{ ...ASKS, threads: asks }]],
    shown: 20,
  });
  // On each tie the larger id comes first: `8e1d420b` before `7410abdd`, and `c65da8df` before
  // `c0f221c1`, which is the newer of the two without the tie.
  expect(ids(merged.rows.slice(0, 4))).toEqual(["8e1d420b", "7410abdd", "c65da8df", "c0f221c1"]);
});

test("Mine leaves out the records the reader did not write in before it takes its 20 rows", () => {
  const merged = mergeThreads({ mine: "alice", routes: MINE, shown: 20 });
  // The tester's quoting reply to the reader's message and the planner's quoting reply to the
  // reader's post begin records the reader wrote nothing in.
  expect(ids(merged.rows)).toEqual([
    "8e1d420b",
    "7410abdd",
    "c0f221c1",
    "c65da8df",
    "2682c0cf",
    "1a21b40d",
    "c67855ec",
    "b0510ddd",
    "633e68bb",
    "579a2db3",
    "d4810ebe",
    "79f8934f",
    "d182c520",
    "a4d1c90c",
    "78003b0e",
    "c5c32d7c",
    "5154cd97",
    "70ef4db2",
    "351f544c",
    "252cd1fb",
  ]);
  // 17 comment records, 14 message records and 12 ask records hold a write of the reader's.
  expect(merged.left).toBe(17 + 14 + 12 - 20);
  const last = mergeThreads({ mine: "alice", routes: MINE, shown: 60 });
  expect(ids(last.rows)).not.toContain("c09d23a1");
  expect(ids(last.rows)).not.toContain("b76c1500");
  expect(last.rows).toHaveLength(43);
});

test("a thread that stands on two pages of its route is drawn once, at its newest place", () => {
  // A copy of the comments' second page that holds the reader's newest comment again, a day
  // older, as a page read before a write moved that thread up would.
  const [newest] = COMMENTS.threads ?? [];
  if (newest === undefined) throw new Error("The comments' first page is empty.");
  const stale = movedTo({ ...COMMENTS_NEXT, threads: [newest] }, "2026-12-05", "2026-12-04");
  const next = {
    ...COMMENTS_NEXT,
    threads: [...(COMMENTS_NEXT.threads ?? []), ...(stale.threads ?? [])],
  };
  const merged = mergeThreads({ routes: [[COMMENTS, next], [MESSAGES], [ASKS]], shown: 60 });
  expect(ids(merged.rows).filter((id) => id === "8e1d420b")).toHaveLength(1);
  expect(ids(merged.rows)[0]).toBe("8e1d420b");
  expect(merged.rows).toHaveLength(52);
});

test("All draws no row while one of its three first pages has not answered", () => {
  const merged = mergeThreads({ routes: [[COMMENTS], [], [ASKS]], shown: 20 });
  expect(merged.rows).toEqual([]);
  expect(merged.refill).toEqual([]);
});
