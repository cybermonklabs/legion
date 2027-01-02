import { expect, test } from "bun:test";

import type { MyReplyRow } from "@legion/contracts";
import { agentRow, replyRow } from "../threads/replies-fixture";
import { answerEntry, answeredAsk, dismissedAskThread } from "./done-fixture";
import { type InboxListRow, rowId, rowStatus, rowType } from "./list-row";

function threadRow(thread: MyReplyRow): InboxListRow {
  return { kind: "thread", thread };
}

test.each([
  [
    "an answered question's thread",
    "question",
    replyRow("t", { ask_type: "question", kind: "ask" }),
  ],
  ["a decision block's thread", "decision", replyRow("t", { ask_type: "decision", kind: "ask" })],
  [
    "an approval request's thread",
    "approval",
    replyRow("t", { ask_type: "approval", kind: "ask" }),
  ],
  ["an ask's thread with no ask type", "question", replyRow("t", { kind: "ask" })],
  ["a comment thread", "comment", replyRow("t", { kind: "comment" })],
  ["an issue message thread", "comment", replyRow("t", { kind: "message" })],
  ["a direct message thread", "agent", agentRow("t")],
] as const)("%s is typed %p", (_name, type, thread) => {
  expect(rowType(threadRow(thread))).toBe(type);
});

test.each([
  [
    "an approval request's thread",
    replyRow("t1", { ask_type: "approval", kind: "ask" }),
    "reply:t1",
  ],
  ["a decision block's thread", replyRow("t2", { ask_type: "decision", kind: "ask" }), "reply:t2"],
  ["a comment thread", replyRow("t3", { kind: "comment" }), "reply:t3"],
  ["an issue message thread", replyRow("t4", { kind: "message" }), "reply:t4"],
  ["a direct message thread", agentRow("t5"), "agent:t5"],
] as const)("the row of %s is addressed %p", (_name, thread, id) => {
  expect(rowId(threadRow(thread))).toBe(id);
});

test.each(["question", "decision", "approval"] as const)(
  "Done keeps an answered %s thread's type and dismissal identity",
  (type) => {
    const id = `answered-${type}`;
    const row: InboxListRow = {
      answered: answeredAsk(
        [answerEntry({ ask_id: id })],
        dismissedAskThread(id, "2026-10-08T06:00:00Z", { ask_type: type })
      ),
      kind: "answered",
    };
    expect(rowType(row)).toBe(type);
    expect(rowId(row)).toBe(`reply:${id}`);
  }
);

test.each([
  ["an issue's thread", threadRow(replyRow("t", { issue_status: "testing" })), "testing"],
  ["a direct message thread", threadRow(agentRow("t")), undefined],
  [
    "an answered question with its thread",
    {
      answered: answeredAsk(
        [answerEntry({ ask_id: "a" })],
        dismissedAskThread("a", "2026-10-08T06:00:00Z", { issue_status: "done" })
      ),
      kind: "answered",
    },
    "done",
  ],
  [
    "an answered question with no thread",
    { answered: answeredAsk([answerEntry({ ask_id: "a" })]), kind: "answered" },
    undefined,
  ],
] satisfies [string, InboxListRow, string | undefined][])(
  "the row of %s has its issue's status, or none: %p",
  (_name, row, status) => {
    expect(rowStatus(row)).toBe(status);
  }
);
