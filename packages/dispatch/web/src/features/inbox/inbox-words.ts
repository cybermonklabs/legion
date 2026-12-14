import type { AskUrgency } from "../../api/types";
import { offlineSurfaceText, stillSendingText, stoppedAnewText } from "../writes/write-words";

export const INBOX_HELD_LEFT = "This item left your Inbox.";
export const INBOX_HELD_ANSWERED_ELSEWHERE = "This ask was answered elsewhere.";
export const INBOX_ARRIVAL_WORDS = {
  asks: (n: number): string => `${n} new ${n === 1 ? "ask" : "asks"} above.`,
  items: (n: number): string => `${n} new ${n === 1 ? "item" : "items"} above.`,
} as const;

export function inboxHeldMovedText(band: string): string {
  return `This item moved to ${band}.`;
}

export const INBOX_LOADING_LABEL = "Loading your inbox";
export const THREAD_LOADING_LABEL = "Opening the thread";
export const CONVERSATION_LOADING_LABEL = "Opening the conversation";
export const PEOPLE_LIST_FAILED = "Could not load the people list.";
export const SUBSCRIBERS_FAILED = "Subscribers unavailable — Envoy listener unreachable.";
export const UNFOLLOW_FAILED = "Could not unfollow.";
export const UNSUBSCRIBE_FAILED = "Could not unsubscribe.";
export const REPLY_FAILED = "Could not post your reply.";
export const ASK_REPLY_SUBJECT = "your reply";
export const ASK_REPLY_OFFLINE = offlineSurfaceText(ASK_REPLY_SUBJECT);
/** What the reply composer says of its write: Dispatch's refusal, and what a reply that ended
 *  without Dispatch's verdict is and what it does once it lands (`stoppedWriteNote`). */
export const REPLY_WORDS = {
  failed: REPLY_FAILED,
  made: "posted",
  what: ASK_REPLY_SUBJECT,
} as const;
export const MARK_ALL_REFUSED_TEXT = "Nothing was marked read.";
export const MARK_ALL_STOPPED_TEXT = stoppedAnewText(
  "the read mark",
  "saved",
  "The Inbox is read again from Dispatch, and Mark all read sends a new mark for any thread still unread."
);
const APPROVE_SUBJECT = "your approval";
const APPROVE_RESULT = "recorded";
export const APPROVE_OFFLINE = offlineSurfaceText(APPROVE_SUBJECT);
export const APPROVE_LATE = stillSendingText("approval", APPROVE_RESULT);

export function openingText(label: string): string {
  return `Opening ${label}`;
}

export function assignToMeFailed(key: string): string {
  return `Could not assign ${key} to you.`;
}

export function snoozeFailed(label: string): string {
  return `Could not snooze ${label}.`;
}

export function snoozePendingText(going: "Snoozing" | "Un-snoozing", label: string): string {
  return `${going} ${label}…`;
}

export function recipientsReadUnsettled(reason: string): string {
  return `Could not load the recipients. ${reason}.`;
}

/** What a send's line says where the Inbox's read after it did not settle, with why. */
export function inboxNotRefreshedText(reason: string): string {
  return `The Inbox has not refreshed. ${reason}.`;
}

/** What the list says where the reader's thread read was refused (`InboxThreadRows.refused`). */
export const THREADS_REFUSED_TEXT = "Could not load your replies.";

/** What a screen reader hears of the Inbox's selection, a range's included. */
export function selectionCountText(n: number): string {
  return `${n} ${n === 1 ? "row" : "rows"} selected`;
}

/** An ask's rewrite badge while a rewrite runs. */
export const REWRITING_TEXT = "Rewriting…";

/** Define's popover while the record's meaning of `words` is out. */
export function definingText(words: string): string {
  return `Defining “${words}”…`;
}

/** Define's popover while the agent's answer is out. */
export const DEFINE_ASKING_AGENT = "Asking the agent";

/** Compose's outcomes where the send's own read after its answer failed, with why. */
export function composeOutcomesUnreadText(reason: string): string {
  return `Could not read where it went since: ${reason}. These are the outcomes Dispatch answered the send with.`;
}

export const SNOOZE_OFFLINE = offlineSurfaceText("the snooze");
export const UNSNOOZE_OFFLINE = offlineSurfaceText("the un-snooze");
/** What a snooze that ended without Dispatch's verdict says of itself (`stoppedWriteNote`):
 *  which way it went - a snooze, or bringing the row back - and what it does once it lands. Said
 *  of the snooze, not in a composer's words of a message. */
export const SNOOZE_STOPPED_WORDS = {
  made: "saved",
  snooze: "the snooze",
  unsnooze: "the un-snooze",
} as const;
export function bulkSnoozeOffline(n: number): string {
  return offlineSurfaceText(`the snooze of ${n} asks`);
}

function threadsOf(n: number): string {
  return `${n} ${n === 1 ? "thread" : "threads"}`;
}

function dismissalOf(n: number): string {
  return `the dismissal of ${threadsOf(n)}`;
}

function restoreOf(n: number): string {
  return `the move of ${threadsOf(n)} back to the Inbox`;
}

const RESTORE_ALL = "the move of every selected thread back to the Inbox";

/** What a Dismiss or a Move to Inbox does once it lands, in the reader's words (`WriteSpec.made`). */
export const DISMISS_MADE = "made";

/** What a Dismiss or a Move to Inbox is called: the `count` threads it names, or, for the paged
 *  Dismissed view's Select all, which names none (`count` undefined), every selected thread. */
export function dismissalSubject(count: number | undefined, restore: boolean): string {
  if (count === undefined) return RESTORE_ALL;
  return restore ? restoreOf(count) : dismissalOf(count);
}

/** What pressing Dismiss or Move to Inbox again does after a press Dispatch has not confirmed. */
export function dismissAgainText(count: number | undefined, restore: boolean): string {
  const them = count === 1 ? "it" : "them";
  return restore
    ? `Moving ${them} back again sends a new write.`
    : `Dismissing ${them} again sends a new write.`;
}

export function dismissOffline(n: number): string {
  return offlineSurfaceText(dismissalOf(n));
}

export function restoreOffline(n: number): string {
  return offlineSurfaceText(restoreOf(n));
}

export const RESTORE_ALL_OFFLINE = offlineSurfaceText(RESTORE_ALL);

export function dismissRefused(n: number, reason: string): string {
  return `Could not dismiss ${threadsOf(n)}: ${reason}.`;
}

export function restoreRefused(n: number, reason: string): string {
  return `Could not move ${threadsOf(n)} back to the Inbox: ${reason}.`;
}

export function dismissStopped(n: number): string {
  return stoppedAnewText(dismissalSubject(n, false), DISMISS_MADE, dismissAgainText(n, false));
}

export function restoreStopped(n: number): string {
  return stoppedAnewText(dismissalSubject(n, true), DISMISS_MADE, dismissAgainText(n, true));
}

/** The Dismissed view's Select all and Move to Inbox, stopped: it names every selected thread,
 *  not a count (`dismissalSubject`). */
export const RESTORE_ALL_STOPPED = stoppedAnewText(
  dismissalSubject(undefined, true),
  DISMISS_MADE,
  dismissAgainText(undefined, true)
);

export function bulkSnoozeRefused(n: number, count: number, reason: string): string {
  return `Could not snooze ${n} of ${count}: ${reason}.`;
}

export function bulkSnoozeMultipleRefusals(
  n: number,
  count: number,
  reason: string,
  others: number
): string {
  return `Could not snooze ${n} of ${count}: ${reason}, and ${others} other reason${others === 1 ? "" : "s"}.`;
}

export function bulkSnoozeStopped(n: number, count: number): string {
  const next =
    n === 1
      ? "It stays marked, and the next pick snoozes it as a new write."
      : "They stay marked, and the next pick snoozes them as a new write.";
  return stoppedAnewText(`the snooze of ${n} of ${count}`, "saved", next);
}
/** The words of the request's documents and of its Approve. */
export const APPROVAL_REQUEST_WORDS = Object.freeze({
  approve: "Approve",
  approved: "Approved",
  approving: "Approving…",
  awaiting: "Awaiting approval",
  /** After a count in the phone item: "2 await you". */
  await_you: "await you",
  /** After one document's name and version in the phone item, read out and in its title:
   *  "Verification v2 awaits you". */
  awaits_you: "awaits you",
  documents: "Documents of this request",
  /** Dispatch's `ASK_EDITED`: a document of the request has a version the reader was not shown. */
  edited:
    "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again.",
  failed: "Could not send your approval.",
  made: APPROVE_RESULT,
  what: APPROVE_SUBJECT,
} as const);

/** Why Ask back and Reply refuse an empty box: each sends what the box holds. */
export const EMPTY_DRAFT_REFUSAL = "Write something first.";

/** The human label of each ask urgency. */
export const URGENCY_LABELS: Record<AskUrgency, string> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  med: "Medium",
};
