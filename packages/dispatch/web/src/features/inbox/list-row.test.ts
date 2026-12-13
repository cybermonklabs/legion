import { expect, test } from "bun:test";

import type { MyReplyRow } from "../../api/types";
import { agentRow, replyRow } from "../threads/replies-fixture";
import { type InboxListRow, rowId, rowType } from "./list-row";

function threadRow(thread: MyReplyRow): InboxListRow {
  return { kind: "thread", thread };
}

// A thread row takes the type of the item its thread starts from: an ask's thread its ask's type,
// which the thread read carries as `ask_type`, a comment thread Comment, an issue message thread
// Message, and a direct message thread with a session Agent message.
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
  // A server that sends no ask_type reads an ask's thread as a question's, the type an ask takes
  // where nothing says it is a decision or an approval.
  ["an ask's thread with no ask type", "question", replyRow("t", { kind: "ask" })],
  ["a comment thread", "comment", replyRow("t", { kind: "comment" })],
  ["an issue message thread", "message", replyRow("t", { kind: "message" })],
  ["a direct message thread", "agent", agentRow("t")],
] as const)("%s is typed %p", (_name, type, thread) => {
  expect(rowType(threadRow(thread))).toBe(type);
});

// The row's id is what `?item=` carries, what `data-inbox-row` names and what the dismiss route
// takes, whose prefixes the contract fixes (`INBOX_DISMISS_ROW_PREFIXES`): it is the thread's kind,
// whatever type the row is drawn as, so a saved `?item=reply:<id>` link still opens its row.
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
