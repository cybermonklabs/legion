import type { MyReplyRow } from "@legion/contracts";

import { checkInSentence } from "./check-in-report";

/**
 * The words a check-in thread's Inbox row shows in place of the thread's first message: the
 * sentence of the agent's newest message, by the rule the head of its pane follows
 * (`checkInSentence`). None where the thread has no check-in or no agent's answer. The row's
 * newest reply is the agent's newest message only while no person replied after it; a row that
 * carries the agent's newest message itself (`agent_reply`) keeps it after a person's reply.
 */
export function checkInReportLine(thread: MyReplyRow): string | undefined {
  if (thread.kind !== "comment" || thread.check_in === undefined) return undefined;
  const newest = thread.reply;
  const message =
    thread.agent_reply ??
    (newest.id === thread.thread_id || newest.author.kind === "user" ? undefined : newest);
  if (message === undefined) return undefined;
  const line = checkInSentence({ firstLine: message.first_line, overall: undefined });
  return line === "" ? undefined : line;
}
