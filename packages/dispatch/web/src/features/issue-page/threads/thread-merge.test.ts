import { expect, test } from "bun:test";
import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "../../../api/types";
import asksThreadBody from "./fixtures/asks-thread.json";
import asksThreadAuthorBody from "./fixtures/asks-thread-author.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInAuthorBody from "./fixtures/comments-in-author.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesInAuthorBody from "./fixtures/messages-in-author.json";
import { mergeThreads, type ThreadPage } from "./thread-merge";

// The pages the server answered (fixtures/README.md): All's three first pages, the comments'
// second page, which the `before` of the first page's last thread reads, and Mine's three pages.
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
  "98a93a5d",
  "ed5883e9",
  "971106d6",
  "a5dc9352",
  "aaf97d0a",
  "247c792f",
  "150b1c16",
  "9462fee4",
  "3f6a90a4",
  "d391f0f2",
  "4debe278",
  "af5d94aa",
  "641167d9",
  "ded250ff",
  "6e895e6e",
  "4c352d51",
  "b16a37d7",
  "3507a090",
  "276354f9",
  "f16f9038",
];

/** All's second 20 rows, once the comments' second page is read. */
const SECOND_TWENTY = [
  "6afcd73a",
  "8769d7a9",
  "276c70f3",
  "430867ad",
  "8c8e615e",
  "5d7c54dd",
  "4e4d9109",
  "514264e2",
  "3e0f8e76",
  "9cec72c0",
  "4034fe78",
  "1f840190",
  "4df11574",
  "e644e233",
  "abe48d02",
  "63c8ebd5",
  "f24b55d1",
  "8734171f",
  "18496ba1",
  "770fd731",
];

test("All draws the first 20 rows of its three first pages in one order, the newest thread first", () => {
  const merged = mergeThreads({ routes: [[COMMENTS], [MESSAGES], [ASKS]], shown: 20 });
  expect(ids(merged.rows)).toEqual(FIRST_TWENTY);
  expect(merged.refill).toEqual([]);
});

test("the count left is the rows read and not drawn and the threads each route holds past its last page", () => {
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
    "47c81a35",
    "b20d1ee3",
    "b64368d6",
    "c17e43c5",
    "a4ac7415",
    "058e0cf2",
    "f8205803",
    "52e1e775",
    "640662c3",
    "6e85643b",
    "94b4981a",
    "e16887a3",
  ]);
});

test("three routes, one of which holds the next 20 rows alone: All reads its next page before it draws them", () => {
  // The messages moved a day later and the asks a day earlier: the messages' 17 rows and the
  // three newest comments are the first 20, and every row after them up to the asks is a
  // comment, the rest of the comments' first page and all of their second.
  const messages = movedTo(MESSAGES, "2026-12-01", "2026-12-02");
  const asks = movedTo(ASKS, "2026-12-01", "2026-11-30");
  const first = mergeThreads({ routes: [[COMMENTS], [messages], [asks]], shown: 20 });
  expect(ids(first.rows.slice(17))).toEqual(["98a93a5d", "971106d6", "aaf97d0a"]);

  const before = mergeThreads({ routes: [[COMMENTS], [messages], [asks]], shown: 40 });
  expect(before.refill).toEqual([0]);
  expect(before.rows).toHaveLength(20);

  const after = mergeThreads({
    routes: [[COMMENTS, COMMENTS_NEXT], [messages], [asks]],
    shown: 40,
  });
  const comments = new Set(
    [...(COMMENTS.items ?? []), ...(COMMENTS_NEXT.items ?? [])].map((row) => row.id)
  );
  const next = after.rows.slice(20);
  expect(next).toHaveLength(20);
  expect(next.every((record) => comments.has(record.thread))).toBe(true);
  expect(ids(next.slice(-3))).toEqual(["6e85643b", "94b4981a", "e16887a3"]);
});

test("two threads on the same last activity are drawn the larger id first", () => {
  // The planner's first question is given the reader's newest comment's time, and the newest
  // message the time of the reader's comment before it.
  const comments = COMMENTS.items ?? [];
  const [newest, second] = comments;
  const asks = (ASKS.items ?? []).map((row) =>
    row.id.startsWith("ed5883e9")
      ? { ...row, last_activity_at: newest?.last_activity_at ?? "" }
      : row
  );
  const messages = (MESSAGES.items ?? []).map((row) =>
    row.id.startsWith("a5dc9352")
      ? { ...row, last_activity_at: second?.last_activity_at ?? "" }
      : row
  );
  const merged = mergeThreads({
    routes: [[COMMENTS], [{ ...MESSAGES, items: messages }], [{ ...ASKS, items: asks }]],
    shown: 20,
  });
  // On each tie the larger id comes first: `ed5883e9` before `98a93a5d`, and `a5dc9352` before
  // `971106d6`, which is the newer of the two without the tie.
  expect(ids(merged.rows.slice(0, 4))).toEqual(["ed5883e9", "98a93a5d", "a5dc9352", "971106d6"]);
});

test("Mine leaves out the records the reader did not write in before it takes its 20 rows", () => {
  const merged = mergeThreads({ mine: "alice", routes: MINE, shown: 20 });
  // The tester's quoting reply to the reader's message and the planner's quoting reply to the
  // reader's post begin records the reader wrote nothing in.
  expect(ids(merged.rows)).toEqual([
    "98a93a5d",
    "ed5883e9",
    "971106d6",
    "a5dc9352",
    "247c792f",
    "150b1c16",
    "9462fee4",
    "3f6a90a4",
    "4debe278",
    "af5d94aa",
    "641167d9",
    "ded250ff",
    "6e895e6e",
    "b16a37d7",
    "3507a090",
    "276354f9",
    "f16f9038",
    "6afcd73a",
    "276c70f3",
    "430867ad",
  ]);
  // 17 comment records, 14 message records and 12 ask records hold a write of the reader's.
  expect(merged.left).toBe(17 + 14 + 12 - 20);
  const last = mergeThreads({ mine: "alice", routes: MINE, shown: 60 });
  expect(ids(last.rows)).not.toContain("d391f0f2");
  expect(ids(last.rows)).not.toContain("94b4981a");
  expect(last.rows).toHaveLength(43);
});

test("a thread that stands on two pages of its route is drawn once, at its newest place", () => {
  // A copy of the comments' second page that holds the reader's newest comment again, a day
  // older, as a page read before a write moved that thread up would.
  const [newest] = COMMENTS.items ?? [];
  if (newest === undefined) throw new Error("The comments' first page is empty.");
  const stale = movedTo({ ...COMMENTS_NEXT, items: [newest] }, "2026-12-01", "2026-11-30");
  const next = {
    ...COMMENTS_NEXT,
    items: [...(COMMENTS_NEXT.items ?? []), ...(stale.items ?? [])],
  };
  const merged = mergeThreads({ routes: [[COMMENTS, next], [MESSAGES], [ASKS]], shown: 60 });
  expect(ids(merged.rows).filter((id) => id === "98a93a5d")).toHaveLength(1);
  expect(ids(merged.rows)[0]).toBe("98a93a5d");
  expect(merged.rows).toHaveLength(52);
});

test("All draws no row while one of its three first pages has not answered", () => {
  const merged = mergeThreads({ routes: [[COMMENTS], [], [ASKS]], shown: 20 });
  expect(merged.rows).toEqual([]);
  expect(merged.refill).toEqual([]);
});
