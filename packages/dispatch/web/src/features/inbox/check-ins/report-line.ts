import type { Actor, MyReplyRow } from "@legion/contracts";
import type { CheckInRowMarkV2, MyReplyRowV2 } from "@legion/contracts/dispatch-api-v2";

import { checkInSentence } from "./check-in-report";

/**
 * A reply row as the Inbox holds it. Read from `GET /api/v2/me/inbox` (`inboxThreadsOf`), the row
 * is whole and carries the two fields only v2 has, the agent's newest message and whether the
 * check-in's newest form still needs the reader; read from v1 it carries neither. The rest of the
 * Inbox types the row as the v1 row, so only the check-in reads these two, and both may be absent.
 */
export type InboxReplyRow = MyReplyRow &
  Partial<Pick<MyReplyRowV2, "agent_reply">> & {
    readonly check_in?: MyReplyRow["check_in"] & Partial<Pick<CheckInRowMarkV2, "from_you">>;
  };

/** Whether the check-in's newest form still needs the reader (From you): false where the row
 *  does not say, as a v1 row never does. */
export function checkInFromYou(thread: InboxReplyRow): boolean {
  return thread.check_in?.from_you ?? false;
}

/** The agent's message that a check-in's Inbox row stands for: its sentence, who wrote it and
 *  when, all three of the one message, so the row never names one writer beside another's words. */
export interface CheckInRowReport {
  readonly at: string;
  readonly author: Actor;
  readonly line: string;
}

/**
 * The message a check-in thread's Inbox row shows in place of the thread's first message: the
 * agent's newest message, with its sentence by the rule the head of its pane follows
 * (`checkInSentence`). None where the thread has no check-in or no agent's answer. The row's
 * newest reply is the agent's newest message only while no person replied after it; a row that
 * carries the agent's newest message itself (`agent_reply`) keeps it after a person's reply.
 */
export function checkInReportLine(thread: InboxReplyRow): CheckInRowReport | undefined {
  if (thread.kind !== "comment" || thread.check_in === undefined) return undefined;
  const newest = thread.reply;
  const message =
    thread.agent_reply ??
    (newest.id === thread.thread_id || newest.author.kind === "user" ? undefined : newest);
  if (message === undefined) return undefined;
  const line = checkInSentence({ firstLine: message.first_line, overall: undefined });
  return line === "" ? undefined : { at: message.created_at, author: message.author, line };
}
