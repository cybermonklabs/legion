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

/**
 * What a Retry under a write's own key promises, and where that promise ends: Dispatch keeps a key
 * `IDEMPOTENCY_KEY_TTL_MS` from its first request, so a Retry later than that is a new write to
 * Dispatch, which may make it a second time. `made` is what the write does once it lands
 * (`delivered`, `saved`).
 */
export function sameKeyRetryNote(made: string): string {
  return `Retry sends it again. If you retry within ${KEY_HOURS} hours of the first try, Dispatch keeps it only once. After ${KEY_HOURS} hours, a Retry is a new write, and it can be ${made} twice.`;
}

/**
 * What a Retry promises once Dispatch has forgotten the write's key: the key has reached the
 * `IDEMPOTENCY_KEY_TTL_MS` Dispatch keeps one for, so Dispatch holds nothing under it and a Retry
 * is a new write, done a second time if the first one landed. `made` is what the write does once
 * it lands (`delivered`, `saved`). The words say "or more" because `keyExpired` turns true at the
 * lifetime itself, not past it: at exactly that hour the key is spent and "more than" would say
 * something the code does not.
 */
export function expiredRetryNote(made: string): string {
  return `The first try is ${KEY_HOURS} hours old or more, so a Retry is a new write. It can be ${made} a second time if the first try was.`;
}

/** What a Retry of an unkeyed write (`PUT` or `DELETE`) does, in the reader's words: it sends no
 *  key, so Dispatch keeps nothing under one for it and making it again is the same change. */
export const UNKEYED_RETRY_NOTE =
  "A Retry sends the same change again, which is the same however often it is made.";

/** What an unkeyed write (`PUT` or `DELETE`) that ended without Dispatch's verdict after its
 *  request went out is called, and what it may have been (`unkeyedStoppedError`): a change, which
 *  may have been made. */
export const UNKEYED_CHANGE_WORDS = { made: "made", what: "this change" } as const;

/** What a stop of an agent's turn from the live view that ended without Dispatch's verdict is
 *  called and may have been (`notConfirmedText`), and what pressing Stop again does: it sends a
 *  new stop under a key of its own, which is harmless, since a second stop of the turn has
 *  nothing more to do (`stoppedWriteNote`'s `anew`). */
export const STOPPED_TURN_STOP_WORDS = {
  anew: "Pressing Stop again sends a new stop.",
  made: "made",
  what: "the stop of this turn",
} as const;

/** What a write does once it lands, in the reader's words, where its spec names no word of its own
 *  (`WriteSpec.made`): the word every write said before writes named their own, so an entry an
 *  older release kept, which names none, is read back as this one (`WriteStorage.load`). */
export const DEFAULT_MADE = "saved";

/** What a write that ended without Dispatch's verdict says first, before what pressing a control
 *  does now (`stoppedWriteNote`, `SendStoppedError`): Dispatch has not confirmed `what`, the
 *  reader's own name for it (`your message`, `your answer`), which may have been `made`. */
export function notConfirmedText(what: string, made: string): string {
  return `Dispatch has not confirmed ${what}: it may have been ${made}.`;
}

/** What a composer's send is, in the reader's words, and what it does once it lands: a comment,
 *  posted on an issue or a document - a suggestion, a question and an edit of a comment among
 *  them - or a message, delivered to a session or as a reply to a message. `label` names the send
 *  on its own, as a row of Kept changes does (`Write.label`), and `noun` inside a sentence. */
export const SEND_KIND_WORDS = {
  comment: { label: "Comment", made: "posted", noun: "comment", what: "your comment" },
  message: { label: "Message", made: "delivered", noun: "message", what: "your message" },
} as const;

export function stoppedAnewText(what: string, made: string, anew: string): string {
  return `${notConfirmedText(what, made)} ${anew}`;
}

/** What a stopped write says of a control with words of its own that makes that very press again
 *  (`StoppedControl.again`): pressing `label` again retries it. */
export function pressAgainText(label: string): string {
  return `Pressing ${label} again retries it.`;
}

export type SendKind = keyof typeof SEND_KIND_WORDS;

/** What a composer's send says once it ended without Dispatch's verdict after a request of it
 *  went out, before what its Retry does (`SendStoppedError` and the errors that extend it), in a
 *  message's words: Dispatch has not confirmed it, and it may have been delivered
 *  (`notConfirmedText`); and what such a send does once it lands. */
export const STOPPED_SEND_WORDS = {
  made: SEND_KIND_WORDS.message.made,
  unconfirmed: notConfirmedText(SEND_KIND_WORDS.message.what, SEND_KIND_WORDS.message.made),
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

/** What a composer's send a reload interrupted before any request of it went out says
 *  (`SendInterruptedError`), in the words of what it is (`SEND_KIND_WORDS`): it was not sent
 *  (`notSentText`), and what its Retry does under its key (`sameKeyRetryNote`). */
export function notSentSendNote({
  made,
  what,
}: {
  readonly made: string;
  readonly what: string;
}): string {
  return `${notSentText(what)} ${sameKeyRetryNote(made)}`;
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

/** What Inbox Compose says of an earlier send at its editor's address that Dispatch has not
 *  confirmed (`sameAddressSendNote`), around that send's text, in the words of what the send is
 *  (`SEND_KIND_WORDS`): first that Dispatch has not confirmed it (`lead`); then what sending the
 *  same text again does - it goes under the send's own key while Dispatch keeps it (`underKey`),
 *  and is a new comment or message, its `noun`, once Dispatch has forgotten the key (`expired`) -
 *  that a first send that landed makes two (`twice`), and where the send is found once the dialog
 *  closes without Discard (`recovery`): a direct message's session, or Pending changes. */
export const SAME_ADDRESS_SEND_WORDS = {
  expired: (noun: string) =>
    `Its key has already expired (${KEY_HOURS} hours old or more). Sending this text again makes a new ${noun}.`,
  lead: "Dispatch has not confirmed this earlier send:",
  recovery: {
    before: "If you close this dialog without discarding, find this send in ",
    elsewhere: "Pending changes",
    session: "the recipient's session",
  },
  twice: {
    comment: "If the first comment was posted, the same text can be posted twice.",
    message: "If the first message arrived, the same text can be delivered twice.",
  },
  underKey: (noun: string) =>
    `Send this exact text here within ${KEY_HOURS} hours of the first attempt to reuse the original key. After that, sending it again makes a new ${noun}.`,
} as const;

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

export function changeCount(n: number): string {
  return `${n} ${n === 1 ? "change" : "changes"}`;
}

export function pendingSavingText(n: number): string {
  return `Saving ${changeCount(n)}…`;
}

export function pendingLateText(n: number): string {
  return `Dispatch has not confirmed ${changeCount(n)} — still trying`;
}

/** What a row of Pending changes says of a write that Dispatch refused, with its reason. */
export function pendingRefusedText(label: string, reason: string): string {
  return `Not saved: ${label} — ${reason}`;
}

export function pendingConflictText(reason: string, label: string): string {
  return `${reason}: ${label}`;
}

export function landedWithoutAnswerText(what: string): string {
  return `${what} was made, but Dispatch lost its answer, so it may take a moment to appear.`;
}

/** The words of the control that drops a write that has not landed: on a surface that took it up
 *  after it ended without Dispatch's verdict (`KeptWriteNotice`), in a row of Pending changes or
 *  of Kept changes, and in a broadcast's row. */
export const DISCARD_LABEL = "Discard";
