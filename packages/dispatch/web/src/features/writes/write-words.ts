import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

export const KEY_HOURS = IDEMPOTENCY_KEY_TTL_MS / 3_600_000;

export function sameKeyRetryNote(made: string): string {
  return `Retry sends it again. If you retry within ${KEY_HOURS} hours of the first try, Dispatch keeps it only once. After ${KEY_HOURS} hours, a Retry is a new write, and it can be ${made} twice.`;
}

export function expiredRetryNote(made: string): string {
  return `The first try is ${KEY_HOURS} hours old or more, so a Retry is a new write. It can be ${made} a second time if the first try was.`;
}

export function secondTimeNote(made: string): string {
  return `With a Retry, it can be ${made} twice.`;
}

export function sentAgainNote(made: string, effect: "expired" | "once" | "twice"): string {
  return effect === "once"
    ? `Sent again within ${KEY_HOURS} hours of the first try, it is ${made} only once. After ${KEY_HOURS} hours, it can be ${made} twice.`
    : `Sent again, it can be ${made} twice.`;
}

export const SAME_KEY_CHANGE_NOTE = `Retry sends it again. If you retry within ${KEY_HOURS} hours of the first try, Dispatch makes this change only once. After ${KEY_HOURS} hours, a Retry is a new write, so check first that nobody has made a newer change.`;

export const EXPIRED_CHANGE_NOTE = `The first try is ${KEY_HOURS} hours old or more, so a Retry is a new write. Check first that nobody has made a newer change.`;

export const SECOND_CHANGE_NOTE =
  "A Retry can make this change a second time, so check first that nobody has made a newer change.";

export const UNKEYED_RETRY_NOTE =
  "A Retry sends the same change again, which is the same however often it is made.";

export const UNKEYED_CHANGE_WORDS = { made: "made", what: "this change" } as const;

export const STOPPED_TURN_STOP_WORDS = {
  anew: "Pressing Stop again sends a new stop.",
  made: "made",
  what: "the stop of this turn",
} as const;

export const DEFAULT_MADE = "saved";

export function notConfirmedText(what: string, made: string): string {
  return `Dispatch has not confirmed ${what}: it may have been ${made}.`;
}

export function lastAnswerText(answer: string): string {
  return answer.trim() === ""
    ? "Dispatch refused the last try and gave no reason."
    : `Dispatch's last answer: "${answer}".`;
}

export const SEND_KIND_WORDS = {
  comment: { label: "Comment", made: "posted", noun: "comment", what: "your comment" },
  message: { label: "Message", made: "delivered", noun: "message", what: "your message" },
} as const;

export const REPLY_SEND_WORDS = { made: "posted", what: "your reply" } as const;

export const STOPPED_SEND_WORDS = {
  made: SEND_KIND_WORDS.message.made,
  unconfirmed: notConfirmedText(SEND_KIND_WORDS.message.what, SEND_KIND_WORDS.message.made),
} as const;

export function stillSendingText(noun: string, made: string): string {
  return `Still sending — Dispatch has not confirmed it yet. It keeps trying, and the ${noun} is ${made} once.`;
}

export function notSentText(what: string): string {
  return `Not sent: this page was closed before ${what} went out.`;
}

export function notSentSendNote({
  made,
  what,
}: {
  readonly made: string;
  readonly what: string;
}): string {
  return `${notSentText(what)} ${sameKeyRetryNote(made)}`;
}

export function notConfirmedRowText(label: string, made: string): string {
  return `Not confirmed: ${label} — it may have been ${made}.`;
}

export function notSentRowText(label: string): string {
  return `Not saved: ${label} — this page was closed before it went out.`;
}

const COPY_MAY_HAVE_SENT = "A copy of this page made before the Discard may already have sent it.";

export function notDiscardedText(what: string): string {
  return `Not discarded: this browser could not remove ${what}, so it is still here. ${COPY_MAY_HAVE_SENT}`;
}

export function notDiscardedSendNote({
  made,
  what,
}: {
  readonly made: string;
  readonly what: string;
}): string {
  return `${notDiscardedText(what)} ${sameKeyRetryNote(made)}`;
}

export function notDiscardedRowText(label: string): string {
  return `Not discarded: ${label} — this browser could not remove it, so it is still here. ${COPY_MAY_HAVE_SENT}`;
}

export const EARLIER_TRY_KEPT_TEXT =
  "Not sent: this browser could not retire the earlier try, so the earlier try is kept here to retry or discard.";

export const KEYED_SEND_LATE_TEXT = stillSendingText("message", STOPPED_SEND_WORDS.made);

export const SAME_ADDRESS_SEND_WORDS = {
  anew: (noun: string) => `Sending this text again makes a new ${noun}.`,
  expired: `Its key has already expired (${KEY_HOURS} hours old or more).`,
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

export const STOPPING_REASON = "The attempt already sent is still out.";

export const STOP_TRYING_LABEL = "Stop trying";
export const STOPPING_LABEL = "Stopping…";

export const DISCARD_LABEL = "Discard";
