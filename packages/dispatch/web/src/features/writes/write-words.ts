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

/** The words of `sameKeyRetryNote` around what the write does once it lands, which it says
 *  twice: before the first, between the two, and after the second. */
export const SAME_KEY_RETRY_WORDS = {
  after: " twice.",
  before: "Retry asks again under the same key, so it is ",
  between: ` at most once if you retry within ${KEY_HOURS} hours of the first try. After that Dispatch no longer knows the key: a Retry is a new write and may be `,
} as const;

/** The words of `expiredRetryNote` around what the write does once it lands. */
export const EXPIRED_RETRY_WORDS = {
  after: " a second time if the first one was.",
  before: `Its key is ${KEY_HOURS} hours old or more, so Dispatch no longer holds it: a Retry is a new write, which can be `,
} as const;

/** What a write does once it lands, in the reader's words, where its spec names no word of its own
 *  (`WriteSpec.made`): the word every write said before writes named their own, so an entry an
 *  older release kept, which names none, is read back as this one (`WriteStorage.load`). */
export const DEFAULT_MADE = "saved";

/** What a composer's send that ended without Dispatch's verdict says before what its Retry does
 *  (`SendStoppedError` and the errors that extend it): Dispatch has not confirmed it, or a reload
 *  ended it before any request of it went out (`notSentText`); and what such a send does once it
 *  lands. */
export const STOPPED_SEND_WORDS = {
  interrupted: notSentText("your message"),
  made: "delivered",
  unconfirmed: "Dispatch has not confirmed this message.",
} as const;

/** The words of `stoppedWriteNote`'s first sentence around what the write is and what it may
 *  have done. */
export const STOPPED_WRITE_WORDS = {
  after: ".",
  before: "Dispatch has not confirmed ",
  between: ": it may have been ",
} as const;

/** What a write says once it is past `SEND_DEADLINE_MS` and still being tried under its key,
 *  which Dispatch takes once: still sending, as any late write is, with `noun` what the write is
 *  (`message`, `answer`) and `made` what it does once it lands (`delivered`, `saved`). */
export function stillSendingText(noun: string, made: string): string {
  return `Still sending — Dispatch has not confirmed it yet. It keeps trying, and the ${noun} is ${made} once.`;
}

/** What a write a reload interrupted before any request of it went out under its key says
 *  (`SendInterruptedError`): it was not sent, with `what` the reader's own name for it (`your
 *  message`, `your answer`). Nothing of it reached Dispatch, so nothing of it may have landed. */
export function notSentText(what: string): string {
  return `Not sent: this page was closed before ${what} went out.`;
}

/** What a row of Pending changes or of Kept changes says of a write that ended without
 *  Dispatch's verdict after its request went out, or may have - the reader stopped it, a reload
 *  interrupted it after its request went out, or its key ran out: Dispatch has not confirmed
 *  `label`, which may have been `made`. */
export function notConfirmedRowText(label: string, made: string): string {
  return `Not confirmed: ${label} — it may have been ${made}.`;
}

/** What a row of Pending changes says of a write a reload interrupted before any request of it
 *  went out (`SendInterruptedError`): `label` was not saved, since nothing of it reached
 *  Dispatch. */
export function notSentRowText(label: string): string {
  return `Not saved: ${label} — this page was closed before it went out.`;
}

/** What a message's send says once it is past `SEND_DEADLINE_MS` (`stillSendingText`). */
export const KEYED_SEND_LATE_TEXT = stillSendingText("message", STOPPED_SEND_WORDS.made);

/** Why Stop trying takes no press once pressed: what a screen reader reads beside it, and its
 *  title where the surface raises tooltips. */
export const STOPPING_REASON = "The attempt already sent is still out.";

/** The control's words: before the reader stops the write, and once they have. */
export const STOP_TRYING_LABEL = "Stop trying";
export const STOPPING_LABEL = "Stopping…";
