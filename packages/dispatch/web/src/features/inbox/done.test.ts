import { expect, test } from "bun:test";

import type { MyAnswerRow, MyReplyRow } from "@legion/contracts";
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

function dismissedComment(id: string, at: string): MyReplyRow {
  return replyRow(id, { dismissed_at: at });
}

function answerAt(askId: string, at: string, overrides: Partial<MyAnswerRow> = {}): MyAnswerRow {
  return answerEntry({ ask_id: askId, at, ref: `/issues/CORE-1/asks/${askId}`, ...overrides });
}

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
      replyEntry({ ask_id: "ask-b", at: "2026-10-08T06:00:00Z" }),
      answerAt("ask-a", "2026-10-08T05:00:00Z"),
      answerAt("ask-b", "2026-10-08T02:00:00Z"),
    ],
    dismissed: [
      dismissedAskThread("ask-a", "2026-10-08T04:00:00Z"),
      dismissedComment("c1", "2026-10-08T03:00:00Z"),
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
  expect(askB.answered.entries.map((entry) => entry.kind)).toEqual(["reply", "answer"]);
  expect(askB.answered.handledAt).toBe("2026-10-08T06:00:00Z");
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

test("a changed row keeps the place it was kept at", () => {
  const answers = [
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
  const changed = [answerAt("ask-49", "2026-10-08T09:00:00Z"), ...page.slice(0, 49)];
  const after = doneRows({
    answers: changed,
    dismissed: [],
    keptAt: new Map([["ask-49", at(10)]]),
    more: { answers: true, dismissed: false },
  });
  expect(after.rows).toHaveLength(50);
  expect(shape(after.rows)).toEqual(shape(before.rows));
  const row = after.rows.find((candidate) => rowId(candidate) === "ask-49");
  if (row?.kind !== "answered") throw new Error("ask-49 is not an answered row");
  expect(row.answered.entries).toHaveLength(1);
  expect(handledWord(row.answered)).toBe("Answer changed");
});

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

test("an answered ask carrying its dismissed thread shows that thread's priority", () => {
  const thread = dismissedAskThread("ask-a", "2026-10-08T04:00:00Z", { resolved_priority: 1 });
  const shown = rowPriority({ kind: "thread", thread });
  expect(shown).not.toEqual(
    rowPriority({ kind: "thread", thread: { ...thread, resolved_priority: null } })
  );
  const withThread = answeredAsk([answerAt("ask-a", "2026-10-08T03:00:00Z")], thread);
  expect(rowPriority({ answered: withThread, kind: "answered" })).toEqual(shown);
});

test("the paging bound draws no row older than a read with more to read, and names that read", () => {
  const answers = [
    answerAt("ask-a", "2026-10-08T05:00:00Z"),
    answerAt("ask-b", "2026-10-08T02:00:00Z"),
  ];
  const dismissed = [
    dismissedComment("c1", "2026-10-08T04:00:00Z"),
    dismissedComment("c2", "2026-10-08T03:00:00Z"),
  ];
  const dismissedBehind = doneRows({
    answers,
    dismissed,
    keptAt: NO_KEPT,
    more: { answers: false, dismissed: true },
  });
  expect(shape(dismissedBehind.rows)).toEqual(["answered:ask-a", "thread:c1", "thread:c2"]);
  expect(dismissedBehind.behind).toBe("dismissed");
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
  const both = doneRows({
    answers,
    dismissed,
    keptAt: NO_KEPT,
    more: { answers: true, dismissed: true },
  });
  expect(both.behind).toBe("dismissed");
  expect(shape(both.rows)).toEqual(["answered:ask-a", "thread:c1", "thread:c2"]);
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
  [
    "an answer taken back",
    [
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        ask_state: "open",
        current: false,
        withdrawn_at: "2026-10-08T04:00:00Z",
      }),
    ],
    undefined,
    "Answer taken back",
  ],
  [
    "an approval taken back",
    [
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        ask_kind: "approval",
        ask_state: "open",
        current: false,
        withdrawn_at: "2026-10-08T04:00:00Z",
      }),
    ],
    undefined,
    "Approval taken back",
  ],
  [
    "a request of changes taken back",
    [
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        answer: {
          at: "2026-10-08T03:00:00Z",
          selected: [REQUEST_CHANGES],
          text: "No.",
          user: "alice",
        },
        ask_kind: "approval",
        ask_state: "open",
        current: false,
        withdrawn_at: "2026-10-08T04:00:00Z",
      }),
    ],
    undefined,
    "Change request taken back",
  ],
  [
    "an answer over one taken back",
    [
      answerAt("ask-1", "2026-10-08T05:00:00Z"),
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        current: false,
        withdrawn_at: "2026-10-08T04:00:00Z",
      }),
    ],
    undefined,
    "Answered again",
  ],
  [
    "an answer over one taken back, itself over a kept answer changed before",
    [
      answerAt("ask-1", "2026-10-08T05:00:00Z"),
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        current: false,
        withdrawn_at: "2026-10-08T04:00:00Z",
      }),
      answerAt("ask-1", "2026-10-08T01:00:00Z", { current: false }),
    ],
    undefined,
    "Answered again",
  ],
  [
    "an answer taken back whose thread was dismissed after",
    [
      answerAt("ask-1", "2026-10-08T03:00:00Z", {
        ask_state: "open",
        current: false,
        withdrawn_at: "2026-10-08T04:00:00Z",
      }),
    ],
    dismissedAskThread("ask-1", "2026-10-08T06:00:00Z"),
    "Dismissed",
  ],
] as const)("the handled word of %s", (_case, entries, thread, word) => {
  expect(
    handledWord(answeredAsk(entries as readonly [MyAnswerRow, ...MyAnswerRow[]], thread))
  ).toBe(word);
});

test.each([
  ["a current answer to an answered question", {}, undefined],
  ["an approval", { ask_kind: "approval" }, "An approval request's answer can't be changed"],
  [
    "a closed approval",
    { ask_kind: "approval", ask_state: "resolved" },
    "An approval request's answer can't be changed",
  ],
  ["a closed question", { ask_state: "resolved" }, "Closed, so it can't be changed"],
  ["a question open again", { ask_state: "open" }, "Open again: answer it from the Inbox"],
  ["an answer replaced since", { current: false }, "Changed since"],
  [
    "a replaced answer of a closed question",
    { ask_state: "resolved", current: false },
    "Closed, so it can't be changed",
  ],
  [
    "an answer taken back from a question now open",
    { ask_state: "open", current: false, withdrawn_at: "2026-10-08T01:30:00Z" },
    "Taken back: answer it again from the Inbox",
  ],
  [
    "an answer taken back from a question someone else answered since",
    { current: false, withdrawn_at: "2026-10-08T01:30:00Z" },
    "Changed since",
  ],
  [
    "an answer taken back from a question closed since",
    { ask_state: "resolved", current: false, withdrawn_at: "2026-10-08T01:30:00Z" },
    "Closed, so it can't be changed",
  ],
  [
    "an approval taken back from a request now open",
    {
      ask_kind: "approval",
      ask_state: "open",
      current: false,
      withdrawn_at: "2026-10-08T01:30:00Z",
    },
    "Taken back: answer it again from the Inbox",
  ],
  [
    "an approval taken back from a request closed since",
    {
      ask_kind: "approval",
      ask_state: "resolved",
      current: false,
      withdrawn_at: "2026-10-08T01:30:00Z",
    },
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
  const changedByYou = answeredAsk([
    answerEntry({ ask_id: "ask-changed" }),
    answerEntry({
      ask_id: "ask-changed",
      current: false,
      through_token: throughToken(["approve"]),
    }),
  ]);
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
