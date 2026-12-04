import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

/**
 * The words a write says while it is out, late or stopped, in one module that imports nothing but
 * a constant of `@legion/contracts`, so every surface that says them - the keyed write
 * (`keyed-write.ts`), the control that stops a late write (`StopTrying.tsx`), and a list of words
 * that must load where no component can, as the issue page's list does for a browser spec's Node
 * loader - reads the one text.
 */

/** How many hours Dispatch keeps a write's key (`IDEMPOTENCY_KEY_TTL_MS`), as a Retry's words say
 *  it: here, and in the issue page's box, which joins its own sentences around it. */
export const KEY_HOURS = IDEMPOTENCY_KEY_TTL_MS / 3_600_000;

/** What Retry does while Dispatch still holds the first try's key, and what changes when the
 *  key expires. `made` is what the write does when it lands (`delivered`, `saved`). */
export function sameKeyRetryNote(made: string): string {
  return `Retry sends it again. If you retry within ${KEY_HOURS} hours of the first try, Dispatch keeps it only once. After ${KEY_HOURS} hours, a Retry is a new write, and it can be ${made} twice.`;
}

/** What Retry does once Dispatch has forgotten the key. "Or more" includes the moment the key
 *  expires (`keyExpired`), when Retry can already make the write a second time. */
export function expiredRetryNote(made: string): string {
  return `The first try is ${KEY_HOURS} hours old or more, so a Retry is a new write. It can be ${made} a second time if the first try was.`;
}

/** What a stopped write says before it explains what Retry does. */
export function notConfirmedText(what: string, made: string): string {
  return `Dispatch has not confirmed ${what}: it may have been ${made}.`;
}

export function stoppedAnewText(what: string, made: string, anew: string): string {
  return `${notConfirmedText(what, made)} ${anew}`;
}

/** What the composer calls a send, and what it does when it lands. */
export const SEND_KIND_WORDS = {
  comment: { made: "posted", what: "your comment" },
  message: { made: "delivered", what: "your message" },
} as const;

export type SendKind = keyof typeof SEND_KIND_WORDS;

/** What a composer's send that ended without Dispatch's verdict says before what its Retry does
 *  (`SendStoppedError` and the errors that extend it): Dispatch has not confirmed it, or a reload
 *  ended it before any answer; and what such a send does once it lands. */
export const STOPPED_SEND_WORDS = {
  interrupted: "Not sent: this page was closed before Dispatch confirmed it.",
  made: SEND_KIND_WORDS.message.made,
  unconfirmed: notConfirmedText(SEND_KIND_WORDS.message.what, SEND_KIND_WORDS.message.made),
} as const;

/** What a write says past its deadline while it is still being tried under its key. */
export function stillSendingText(noun: string, made: string): string {
  return `Still sending — Dispatch has not confirmed it yet. It keeps trying, and the ${noun} is ${made} once.`;
}

/** What a late message says once it is past `SEND_DEADLINE_MS`. */
export const KEYED_SEND_LATE_TEXT = stillSendingText("message", STOPPED_SEND_WORDS.made);

/** What a write surface says while the browser is offline. */
export function offlineSurfaceText(what: string): string {
  return `Offline: ${what} is kept in this tab and sent when Dispatch can be reached.`;
}

/** What Pending changes says while the browser is offline. */
export function pendingOfflineText(n: number): string {
  return `${changeCount(n)} kept in this tab until Dispatch can be reached`;
}

/** Why Stop trying takes no press once pressed: what a screen reader reads beside it, and its
 *  title where the surface raises tooltips. */
export const STOPPING_REASON = "The attempt already sent is still out.";

/** The control's words: before the reader stops the write, and once they have. */
export const STOP_TRYING_LABEL = "Stop trying";
export const STOPPING_LABEL = "Stopping…";

export const NO_KEY_RETRY_TEXT =
  "A Retry sends the same change again, which is the same however often it is made.";

export function changeCount(n: number): string {
  return `${n} ${n === 1 ? "change" : "changes"}`;
}

export function pendingSavingText(n: number): string {
  return `Saving ${changeCount(n)}…`;
}

export function pendingLateText(n: number): string {
  return `Dispatch has not confirmed ${changeCount(n)} — still trying`;
}

export const PENDING_REFUSAL_REASONS = {
  interrupted: "this page was closed before Dispatch confirmed it.",
  unconfirmed: "Dispatch has not confirmed it.",
} as const;

export function pendingRefusedText(label: string, reason: string): string {
  return `Not saved: ${label} — ${reason}`;
}

export function pendingConflictText(reason: string, label: string): string {
  return `${reason}: ${label}`;
}

export function landedWithoutAnswerText(what: string): string {
  return `${what} was made, but Dispatch lost its answer, so it may take a moment to appear.`;
}
