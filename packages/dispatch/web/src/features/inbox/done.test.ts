/**
 * What Done lists and says of each row (`done.ts`, dispatch://INFRA-8121/spec R1 to R4): the union
 * of the reader's dismissed threads and answered asks, each thread once, newest handled first;
 * the place a changed row keeps; the paging bound; the handled words; the reasons a row offers no
 * Change answer; and Answered by.
 */
import { expect, test } from "bun:test";

import type { MyAnswerRow, MyReplyRow } from "../../api/types";
import { replyRow } from "../threads/replies-fixture";
import {
  answeredBy,
  answeredThroughApproveToken,
  doneRows,
  handledWord,
  inAnsweredByFilter,
  newestAnswer,
  REQUEST_CHANGES,
  unchangeableReason,
} from "./done";
import {
  answerEntry,
  answeredAsk,
  dismissedAskThread,
  replyEntry,
  throughToken,
} from "./done-fixture";
import { type InboxListRow, rowId, rowPriority } from "./list-row";

const NO_KEPT: ReadonlyMap<string, string> = new Map();
const NO_MORE = { answers: false, dismissed: false } as const;

test("equal handled times use descending entity ids, independent of read order or row kind", () => {
  const at = "2026-10-08T03:00:00Z";
  const threads = ["d10", "d2", "d1"].map((id) => dismissedComment(id, at));
  for (const dismissed of [threads, [...threads].reverse()]) {
    expect(
      doneRows({
        answers: [answerAt("f", at)],
        dismissed,
        keptAt: NO_KEPT,
        more: NO_MORE,
      }).rows.map(rowId)
    ).toEqual(["f", "reply:d2", "reply:d10", "reply:d1"]);
  }
});

/** A thread row the reader dismissed at `at`: a comment thread, which no answer is. */
function dismissedComment(id: string, at: string): MyReplyRow {
  return replyRow(id, { dismissed_at: at });
}

/** An answer of the reader's on `askId` at `at`. */
function answerAt(askId: string, at: string, overrides: Partial<MyAnswerRow> = {}): MyAnswerRow {
  return answerEntry({ ask_id: askId, at, ref: `/issues/CORE-1/asks/${askId}`, ...overrides });
}

/** Each row as its kind and its own id: the answered ask's id, with its thread's id where it
 *  carries one; a thread's thread id. */
function shape(rows: readonly InboxListRow[]): string[] {
  return rows.map((row) => {
    if (row.kind === "answered") {
      const { thread } = row.answered;
      return thread === undefined
        ? `answered:${row.answered.id}`
        : `answered:${row.answered.id}+thread`;
    }
    if (row.kind === "thread") return `thread:${row.thread.thread_id}`;
    return `ask:${row.ask.id}`;
  });
}

test("Done is the union of the two reads, each thread once, newest handled first", () => {
  const { behind, rows } = doneRows({
    answers: [
      // Newest first, as the read answers: ask-b twice (a reply over its answer), ask-a once.
      replyEntry({ ask_id: "ask-b", at: "2026-10-08T06:00:00Z" }),
      answerAt("ask-a", "2026-10-08T05:00:00Z"),
      answerAt("ask-b", "2026-10-08T02:00:00Z"),
    ],
    dismissed: [
      // ask-a's thread is the ask itself: one row, the answered ask, carrying the thread.
      dismissedAskThread("ask-a", "2026-10-08T04:00:00Z"),
      dismissedComment("c1", "2026-10-08T03:00:00Z"),
      // An ask's thread the reader dismissed but never answered or replied on is a thread row.
      dismissedAskThread("ask-z", "2026-10-08T01:00:00Z"),
    ],
    keptAt: NO_KEPT,
    more: NO_MORE,
  });
  expect(behind).toBeUndefined();
  expect(shape(rows)).toEqual([
    "answered:ask-b",
    "answered:ask-a+thread",
    "thread:c1",
    "thread:ask-z",
  ]);
  const [askB, askA] = rows as [InboxListRow, InboxListRow];
  if (askB.kind !== "answered" || askA.kind !== "answered") throw new Error("not answered rows");
  // Every entry of the ask, newest first, is the row's record.
  expect(askB.answered.entries.map((entry) => entry.kind)).toEqual(["reply", "answer"]);
  expect(askB.answered.handledAt).toBe("2026-10-08T06:00:00Z");
  // The answer came after the dismissal, so the answer places the row; the row is drawn as its
  // thread's row, so Move to Inbox names the row it is drawn as.
  expect(askA.answered.handledAt).toBe("2026-10-08T05:00:00Z");
  expect(rowId(askA)).toBe("reply:ask-a");
  expect(rowId(askB)).toBe("ask-b");
});

test("an answered ask whose thread was dismissed after its answer is placed by the dismissal", () => {
  const { rows } = doneRows({
    answers: [answerAt("ask-a", "2026-10-08T01:00:00Z"), answerAt("ask-b", "2026-10-08T02:00:00Z")],
    dismissed: [dismissedAskThread("ask-a", "2026-10-08T03:00:00Z")],
    keptAt: NO_KEPT,
    more: NO_MORE,
  });
  expect(shape(rows)).toEqual(["answered:ask-a+thread", "answered:ask-b"]);
  const [first] = rows as [InboxListRow];
  if (first.kind !== "answered") throw new Error("not an answered row");
  expect(first.answered.handledAt).toBe("2026-10-08T03:00:00Z");
});

// A row whose answer the reader changed from Done keeps the place it had, so the list does not
// move under them after a save; every other row is placed by its newest act.
test("a changed row keeps the place it was kept at", () => {
  const answers = [
    // ask-old's answer was just changed: the read now puts it first.
    answerAt("ask-old", "2026-10-08T09:00:00Z"),
    answerAt("ask-old", "2026-10-08T01:00:00Z", { current: false }),
    answerAt("ask-mid", "2026-10-08T05:00:00Z"),
  ];
  const unkept = doneRows({ answers, dismissed: [], keptAt: NO_KEPT, more: NO_MORE });
  expect(shape(unkept.rows)).toEqual(["answered:ask-old", "answered:ask-mid"]);
  const kept = doneRows({
    answers,
    dismissed: [],
    keptAt: new Map([["ask-old", "2026-10-08T01:00:00Z"]]),
    more: NO_MORE,
  });
  expect(shape(kept.rows)).toEqual(["answered:ask-mid", "answered:ask-old"]);
});

// Review #1: whether a row is drawn is read off its newest act, never off the place it keeps. A
// change of the oldest answer a page of 50 loaded moves that page's oldest event forward, and a
// kept place below the new bound must not take the changed row off the list.
test("changing the oldest answer of a loaded page keeps its row, in the place it had", () => {
  const at = (minute: number) => `2026-10-08T03:${String(minute).padStart(2, "0")}:00Z`;
  const page = Array.from({ length: 50 }, (_, index) => answerAt(`ask-${index}`, at(59 - index)));
  const before = doneRows({
    answers: page,
    dismissed: [],
    keptAt: NO_KEPT,
    more: { answers: true, dismissed: false },
  });
  expect(shape(before.rows).at(-1)).toBe("answered:ask-49");
  // The change puts ask-49's new answer first, and its old one on the page behind.
  const changed = [answerAt("ask-49", "2026-10-08T09:00:00Z"), ...page.slice(0, 49)];
  const after = doneRows({
    answers: changed,
    dismissed: [],
    keptAt: new Map([["ask-49", at(10)]]),
    more: { answers: true, dismissed: false },
  });
  expect(after.rows).toHaveLength(50);
  expect(shape(after.rows)).toEqual(shape(before.rows));
  // Its old answer is on the page behind, yet the row says the reader changed it.
  const row = after.rows.find((candidate) => rowId(candidate) === "ask-49");
  if (row?.kind !== "answered") throw new Error("ask-49 is not an answered row");
  expect(row.answered.entries).toHaveLength(1);
  expect(handledWord(row.answered)).toBe("Answer changed");
});

// A press of Change answer that saved nothing leaves the row's word as it was.
test("a kept place with no newer answer leaves the row Answered", () => {
  const answer = answerAt("ask-a", "2026-10-08T03:00:00Z");
  const { rows } = doneRows({
    answers: [answer],
    dismissed: [],
    keptAt: new Map([["ask-a", answer.at]]),
    more: NO_MORE,
  });
  const [row] = rows;
  if (row?.kind !== "answered") throw new Error("ask-a is not an answered row");
  expect(handledWord(row.answered)).toBe("Answered");
});

// An answered ask that carries its dismissed thread keeps the priority that thread's row showed,
// so the Priority filter keeps what it kept in the Dismissed view.
test("an answered ask carrying its dismissed thread shows that thread's priority", () => {
  const thread = dismissedAskThread("ask-a", "2026-10-08T04:00:00Z", { resolved_priority: 1 });
  const shown = rowPriority({ kind: "thread", thread });
  expect(shown).not.toEqual(
    rowPriority({ kind: "thread", thread: { ...thread, resolved_priority: null } })
  );
  const withThread = answeredAsk([answerAt("ask-a", "2026-10-08T03:00:00Z")], thread);
  expect(rowPriority({ answered: withThread, kind: "answered" })).toEqual(shown);
});

// A later page never puts a row above one already drawn: a row is drawn only when it is newer
// than the oldest row loaded by each read that has another page, and Show more reads the read
// that set that bound.
test("the paging bound draws no row older than a read with more to read, and names that read", () => {
  const answers = [
    answerAt("ask-a", "2026-10-08T05:00:00Z"),
    answerAt("ask-b", "2026-10-08T02:00:00Z"),
  ];
  const dismissed = [
    dismissedComment("c1", "2026-10-08T04:00:00Z"),
    dismissedComment("c2", "2026-10-08T03:00:00Z"),
  ];
  // The dismissed read has more, and its oldest is 03:00: ask-b, at 02:00, waits.
  const dismissedBehind = doneRows({
    answers,
    dismissed,
    keptAt: NO_KEPT,
    more: { answers: false, dismissed: true },
  });
  expect(shape(dismissedBehind.rows)).toEqual(["answered:ask-a", "thread:c1", "thread:c2"]);
  expect(dismissedBehind.behind).toBe("dismissed");
  // The answers read has more, and its oldest is 02:00: every row loaded is drawn.
  const answersBehind = doneRows({
    answers,
    dismissed,
    keptAt: NO_KEPT,
    more: { answers: true, dismissed: false },
  });
  expect(shape(answersBehind.rows)).toEqual([
    "answered:ask-a",
    "thread:c1",
    "thread:c2",
    "answered:ask-b",
  ]);
  expect(answersBehind.behind).toBe("answers");
  // Both have more: the newer of the two oldest is the bound, and its read is behind.
  const both = doneRows({
    answers,
    dismissed,
    keptAt: NO_KEPT,
    more: { answers: true, dismissed: true },
  });
  expect(both.behind).toBe("dismissed");
  expect(shape(both.rows)).toEqual(["answered:ask-a", "thread:c1", "thread:c2"]);
  // A read with more but nothing loaded sets no bound and is still read next.
  expect(
    doneRows({ answers: [], dismissed, keptAt: NO_KEPT, more: { answers: true, dismissed: false } })
      .behind
  ).toBe("answers");
});

test.each([
  ["an answer", [answerAt("ask-1", "2026-10-08T03:00:00Z")], undefined, "Answered"],
  [
    "an answer over an earlier answer",
    [
      answerAt("ask-1", "2026-10-08T03:00:00Z"),
      answerAt("ask-1", "2026-10-08T01:00:00Z", { current: false }),
    ],
    undefined,
    "Answer changed",
  ],
  [
    "an answer over an earlier reply",
    [answerAt("ask-1", "2026-10-08T03:00:00Z"), replyEntry({ at: "2026-10-08T01:00:00Z" })],
    undefined,
    "Answered",
  ],
  [
    "an approval",
    [answerAt("ask-1", "2026-10-08T03:00:00Z", { ask_kind: "approval" })],
    undefined,
    "Approved",
  ],
  [
    "a request of changes",
    [
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        answer: {
          at: "2026-10-08T03:00:00Z",
          selected: [REQUEST_CHANGES],
          text: "No.",
          user: "alice",
        },
        ask_kind: "approval",
      }),
    ],
    undefined,
    "Changes requested",
  ],
  [
    "a reply over an answer",
    [replyEntry({ at: "2026-10-08T05:00:00Z" }), answerAt("ask-1", "2026-10-08T03:00:00Z")],
    undefined,
    "Replied",
  ],
  [
    "an answer whose thread was dismissed after it",
    [answerAt("ask-1", "2026-10-08T03:00:00Z")],
    dismissedAskThread("ask-1", "2026-10-08T04:00:00Z"),
    "Dismissed",
  ],
  [
    "an answer after its thread was dismissed",
    [answerAt("ask-1", "2026-10-08T05:00:00Z")],
    dismissedAskThread("ask-1", "2026-10-08T04:00:00Z"),
    "Answered",
  ],
] as const)("the handled word of %s", (_case, entries, thread, word) => {
  expect(
    handledWord(answeredAsk(entries as readonly [MyAnswerRow, ...MyAnswerRow[]], thread))
  ).toBe(word);
});

test.each([
  ["a current answer to an answered question", {}, undefined],
  ["an approval", { ask_kind: "approval" }, "An approval can't be changed"],
  // An approval says so whatever its ask's state.
  [
    "a closed approval",
    { ask_kind: "approval", ask_state: "resolved" },
    "An approval can't be changed",
  ],
  ["a closed question", { ask_state: "resolved" }, "Closed, so it can't be changed"],
  ["a question open again", { ask_state: "open" }, "Open again: answer it from the Inbox"],
  ["an answer replaced since", { current: false }, "Changed since"],
  // A replaced answer of a question closed since is the closed question's.
  [
    "a replaced answer of a closed question",
    { ask_state: "resolved", current: false },
    "Closed, so it can't be changed",
  ],
] as const)("the reason %s offers no Change answer", (_case, overrides, reason) => {
  expect(unchangeableReason(answerEntry(overrides))).toBe(reason);
});

test("an answer through a personal token is marked only where the token holds approve", () => {
  expect(answeredThroughApproveToken(answerEntry())).toBe(false);
  expect(answeredThroughApproveToken(undefined)).toBe(false);
  expect(
    answeredThroughApproveToken(answerEntry({ through_token: throughToken(["person", "approve"]) }))
  ).toBe(true);
  expect(
    answeredThroughApproveToken(answerEntry({ through_token: throughToken(["person"]) }))
  ).toBe(false);
  expect(answeredThroughApproveToken(answerEntry({ through_token: throughToken(null) }))).toBe(
    false
  );
});

test("Answered by names the newest answer's maker, and keeps no dismissed thread under any choice", () => {
  const approveToken = answeredAsk([
    answerEntry({ ask_id: "ask-agent", through_token: throughToken(["approve"]) }),
  ]);
  const plainToken = answeredAsk([
    answerEntry({ ask_id: "ask-token", through_token: throughToken(["person"]) }),
  ]);
  const browser = answeredAsk([answerEntry({ ask_id: "ask-you" })]);
  const replyOnly = answeredAsk([replyEntry({ ask_id: "ask-reply" })]);
  // The newest answer decides: the reader changed an agent's answer in the browser.
  const changedByYou = answeredAsk([
    answerEntry({ ask_id: "ask-changed" }),
    answerEntry({
      ask_id: "ask-changed",
      current: false,
      through_token: throughToken(["approve"]),
    }),
  ]);
  // A reply over an agent's answer leaves the answer the agent's.
  const repliedOverAgent = answeredAsk([
    replyEntry({ ask_id: "ask-replied" }),
    answerEntry({ ask_id: "ask-replied", through_token: throughToken(["approve"]) }),
  ]);
  expect(answeredBy(approveToken)).toBe("agent");
  expect(answeredBy(plainToken)).toBe("you");
  expect(answeredBy(browser)).toBe("you");
  expect(answeredBy(replyOnly)).toBeUndefined();
  expect(answeredBy(changedByYou)).toBe("you");
  expect(answeredBy(repliedOverAgent)).toBe("agent");
  expect(newestAnswer(repliedOverAgent.entries)?.kind).toBe("answer");

  const rows: InboxListRow[] = [
    { answered: approveToken, kind: "answered" },
    { answered: plainToken, kind: "answered" },
    { answered: browser, kind: "answered" },
    { answered: replyOnly, kind: "answered" },
    { kind: "thread", thread: dismissedComment("c1", "2026-10-08T03:00:00Z") },
  ];
  const kept = (chosen: Parameters<typeof inAnsweredByFilter>[1]) =>
    rows.filter((row) => inAnsweredByFilter(row, chosen)).map((row) => rowId(row));
  expect(kept(undefined)).toEqual(["ask-agent", "ask-token", "ask-you", "ask-reply", "reply:c1"]);
  expect(kept([])).toEqual(["ask-agent", "ask-token", "ask-you", "ask-reply", "reply:c1"]);
  expect(kept(["agent"])).toEqual(["ask-agent"]);
  expect(kept(["you"])).toEqual(["ask-token", "ask-you"]);
  expect(kept(["agent", "you"])).toEqual(["ask-agent", "ask-token", "ask-you"]);
});
