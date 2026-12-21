/**
 * How a message's delivery attempt reads: its outcome, the lines it reads as, whether its Retry
 * is safe and what its retry row says, and the replies its session's cannot-tell reply replaced.
 * A module of its own, apart from `delivery.ts`, which the entry chunk carries: only the lazy
 * pages and the Inbox's agent thread (`inbox/agent-thread-turns.tsx`), which loads it on first
 * open, read an attempt this way.
 */
import type { Message, MessageDelivery } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { POSSIBLY_DELIVERED_CAUSES } from "@legion/contracts/dispatch-api-constants";

import {
  type DeliveryOutcome,
  deliveryOutcomeState,
  insideDuplicateWindow,
  rowAnsweredWithError,
  unlessRestarted,
} from "./delivery";

/** A message's delivery attempt as the delivery rules read it (`attemptOutcome`, `isSafeRetry`,
 *  `failureGuidance`): how it stands, its receipt evidence and the error stored on it. Every
 *  surface that draws a message's attempts maps the row here, so each reads the same facts. */
export function deliveryOutcome(
  row: MessageDelivery
): DeliveryOutcome & Pick<MessageDelivery, "error"> {
  return {
    // Acceptance reserves the message; only its receipt or stored reply proves delivery.
    acceptedAs: row.accepted_as,
    answeredWithError: rowAnsweredWithError(row),
    createdAt: row.created_at,
    duplicate: row.duplicate,
    error: row.error,
    handoff: row.handoff,
    heldReason: row.held_reason,
    replyId: row.reply_id,
    replyReason: row.reply_reason,
    state: deliveryOutcomeState(row.state),
    taken: row.taken,
    withdrawnAt: row.withdrawn_at,
    writeReceipt: row.write_receipt,
    writeReceiptExpiredAt: row.write_receipt_expired_at,
  };
}

/** The latest attempt's outcome, not the reservation that prevents retrying the same message.
 *  A stored reply wins. An envelope-backed legacy error reply or a receipt-aware non-expiry
 *  failure wins over withdrawal and legacy acceptance. The receipt-aware failure does not prove
 *  which writer stored it. Otherwise a withdrawal wins over a positive native receipt and
 *  everything below it. Without a withdrawal, a positive native receipt keeps its precedence
 *  over failure, and the session's report of a take whose transcript record is missing
 *  (`taken`) comes next. Dispatch's own expiry reads unconfirmed with its late-arrival warning,
 *  then comes waiting for the session. A failure stored after the expiry clears that fact, so it
 *  is told from the expiry by the fact, never by its words. Missing receipts otherwise retain the
 *  older protocol's acceptance precedence. The session's reply that whether it has the message
 *  cannot be told (`replyReason`) reads not yet known: below every decided outcome above it, and
 *  above the hold, a gone session, the older acceptance and Dispatch's own expiry, whose words
 *  would say more than is known. Once its session is gone or Dispatch's expiry passes, an attempt
 *  whose session records its handoffs reads by that record alone: pending, the undecided input's
 *  held line, where the handoff is recorded, since the Send may already have arrived, and
 *  unconfirmed where it is not, since it never left the session's host. A held attempt reads
 *  pending, and once its session is gone or Dispatch's expiry passes, unconfirmed, unless the
 *  session was handed it and has not decided it (`undecided_input`, `awaiting_take`): that one
 *  still reads pending. */
export type AttemptOutcome =
  | "none"
  | "withdrawn"
  | "answered"
  | "legacy-accepted"
  | "written"
  | "taken"
  | "not-yet-known"
  | "pending"
  | "unconfirmed"
  | "refused"
  | "sending"
  | "queued"
  | "sent";

/** Whether the attempt's session is gone, or Dispatch's expiry of the attempt passed. */
function ended(latest: Pick<DeliveryOutcome, "sessionGone" | "writeReceiptExpiredAt">): boolean {
  return latest.sessionGone === true || latest.writeReceiptExpiredAt != null;
}

export function attemptOutcome(
  latest:
    | Pick<
        DeliveryOutcome,
        | "state"
        | "error"
        | "acceptedAs"
        | "answeredWithError"
        | "writeReceipt"
        | "writeReceiptExpiredAt"
        | "replyId"
        | "withdrawnAt"
        | "heldReason"
        | "replyReason"
        | "handoff"
        | "sessionGone"
      >
    | undefined
): AttemptOutcome {
  if (latest === undefined) return "none";
  if (latest.replyId != null) return "answered";
  if (
    latest.state === "failed" &&
    latest.error != null &&
    latest.writeReceiptExpiredAt == null &&
    (latest.writeReceipt != null || latest.answeredWithError === true) &&
    (latest.withdrawnAt != null || latest.writeReceipt !== "written")
  )
    return "refused";
  if (latest.withdrawnAt != null) return "withdrawn";
  if (latest.writeReceipt === "written") return "written";
  if (latest.writeReceipt === "taken") return "taken";
  if (latest.replyReason === "transcript_unread") return "not-yet-known";
  if (latest.handoff === "recorded" && ended(latest)) return "pending";
  if (latest.handoff === "pending" && ended(latest)) return "unconfirmed";
  if (latest.heldReason != null) {
    if (latest.heldReason === "undecided_input" || latest.heldReason === "awaiting_take")
      return "pending";
    return ended(latest) ? "unconfirmed" : "pending";
  }
  // With no receipt or envelope-backed error reply, the older plugin's acceptance still means
  // delivered: a later listener failure cannot undo the session's claim that it took the Send.
  if (latest.acceptedAs === "user_turn" && latest.writeReceipt == null) return "legacy-accepted";
  if (latest.writeReceiptExpiredAt != null) return "unconfirmed";
  if (latest.state === "failed") return "refused";
  if (latest.writeReceipt === "pending") return "pending";
  if (latest.state === "queued") return "queued";
  if (latest.state === "pending") return "sending";
  return "sent";
}

/** Acceptance reserves the stored message, so neither Retry nor a mode change can send it again.
 *  It does not prove a native write. As with its outcome, only the latest attempt decides. */
export function acceptedAsUserTurn(
  attempts: readonly Pick<DeliveryOutcome, "acceptedAs">[]
): boolean {
  return attempts.at(-1)?.acceptedAs === "user_turn";
}

/** A confirmed native write, without claiming that the session stored an answer. */
export const nativeWrittenText = "Delivered to the session's conversation.";

/** The waiting line: an accepted attempt whose transcript write or reply has not come yet. */
const waitingText = "Waiting for the session to confirm a transcript write or store a reply.";

/** Presentation text for native outcomes, shared by cards, Inbox and the live transcript.
 *  A new Send is a new stored message, not a Retry of an accepted one. */
export function nativeWriteNotice(outcome: AttemptOutcome): string | undefined {
  if (outcome === "written") return nativeWrittenText;
  if (outcome === "pending") return waitingText;
  if (outcome === "unconfirmed")
    return "Not delivered: the session ended without confirming a transcript write or storing a reply. It may still arrive if the session resumes. You can send a new message, including to a new session; if this session resumes, both messages may arrive.";
  return undefined;
}

/** The words of the session's reply that whether it has the message cannot be told
 *  (`not-yet-known`), claude-envoy's `NATIVE_WRITE_UNKNOWN_REPLY`. */
export const notYetKnownText =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";

/** Whether `reply` is the moved-Send reply (`MOVED_ACCEPTED_SEND_REPLY`) its session posted under
 *  `parent` that the same session's cannot-tell reply has since replaced: no attempt of `parent`
 *  names it as its reply, and an attempt of that session holds the cannot-tell reason and no reply.
 *  Dispatch keeps such a reply as a message of the conversation, so no surface draws it or reads it
 *  as an answer (`shownReplies`), and the attempt reads not yet known in its place. Dispatch's
 *  unread count leaves it out by the same rule (`unreadDirectRepliesCTE`,
 *  `packages/envoy/internal/dispatch/api/unread_replies.go`). */
export function replacedMovedReply(
  reply: Pick<Message, "author" | "body" | "id" | "in_reply_to">,
  parent: Pick<Message, "deliveries" | "id"> | undefined
): boolean {
  if (
    parent === undefined ||
    reply.in_reply_to !== parent.id ||
    reply.author.kind !== "session" ||
    reply.body !== MOVED_ACCEPTED_SEND_REPLY
  )
    return false;
  const attempts = parent.deliveries ?? [];
  return (
    !attempts.some((attempt) => attempt.reply_id === reply.id) &&
    attempts.some(
      (attempt) =>
        attempt.session_id === reply.author.id &&
        attempt.reply_id == null &&
        attempt.reply_reason === "transcript_unread"
    )
  );
}

/** The replies of a conversation, `read`, that a surface draws, in the read's order: every one but
 *  a moved-Send reply that its session's cannot-tell reply replaced (`replacedMovedReply`). */
export function shownReplies<
  Reply extends Pick<Message, "author" | "body" | "deliveries" | "id" | "in_reply_to">,
>(read: { readonly message: Reply; readonly replies?: readonly Reply[] | null }): Reply[] {
  const replies = read.replies ?? [];
  const byId = new Map<string, Reply>([read.message, ...replies].map((item) => [item.id, item]));
  return replies.filter((reply) => !replacedMovedReply(reply, byId.get(reply.in_reply_to ?? "")));
}

/** The undecided input's held line, which stands in the waiting line's place. */
const undecidedInputText =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";

/** The words of a take whose transcript record is missing (`taken`), from the session's report
 *  of it. A take whose row is not saved yet says so. A take a restart found with its turn
 *  incomplete says the session stopped before the turn finished, or, where the turn reached its
 *  own result, that its record was not saved; then the tool requests it recorded, that it recorded
 *  none, or that it may have started tools it could not record; then, where the restarted
 *  session's history lacks it, says so. A report the reader does not know reads as one that could
 *  not record its tools. */
export function takenText(taken: MessageDelivery["taken"]): string {
  if (taken?.reason === "row_unsaved")
    return "Taken by the session; its transcript record is not saved yet. It was not sent again.";
  const opening =
    taken?.turn_ended === true
      ? "Taken by the session; its transcript record was not saved."
      : "Taken by the session; the session stopped before this turn finished.";
  const tools = taken?.tools ?? [];
  const toolSentence =
    taken?.tool_record === "named" && tools.length > 0
      ? `It may have started these tools: ${tools.join(", ")}.`
      : taken?.tool_record === "none"
        ? "It recorded no tool use."
        : "The session may have started tools that Legion could not record.";
  const history =
    taken?.history_lost === true
      ? " The restarted session's history does not hold this message."
      : "";
  return `${opening} ${toolSentence}${history}`;
}

/** The lines an attempt reads as on the card and the live row, the first in the waiting line's
 *  place. A Send the session was handed and has not decided reads the undecided input's held line
 *  there: the undecided input itself, a Send awaiting its take once its session is gone or
 *  Dispatch's expiry has passed, and a Send whose recorded handoff's session is gone, since each
 *  may already have arrived. A take whose transcript record is missing reads `takenText`. Any
 *  other attempt reads `nativeWriteNotice` there. Then come a not-yet-known reply's words, which
 *  head the lines of an attempt never accepted as a turn, since it never waited on a transcript
 *  write, and the held line of any other hold while the attempt waits or its session left. Empty
 *  for an outcome the surface words itself. */
export function attemptLines(
  outcome: AttemptOutcome,
  attempt:
    | Pick<
        DeliveryOutcome,
        "acceptedAs" | "heldReason" | "sessionGone" | "writeReceiptExpiredAt" | "handoff" | "taken"
      >
    | undefined
): string[] {
  if (outcome === "taken") return [takenText(attempt?.taken)];
  const reason = attempt?.heldReason ?? null;
  const gone = attempt !== undefined && ended(attempt);
  const undecided =
    reason === "undecided_input" ||
    (reason === "awaiting_take" && gone) ||
    (attempt?.handoff === "recorded" && gone);
  const held = heldNotice(reason);
  if (outcome === "not-yet-known") {
    if (undecided) return [undecidedInputText, notYetKnownText];
    const lines =
      attempt?.acceptedAs === "user_turn" ? [waitingText, notYetKnownText] : [notYetKnownText];
    return held === undefined ? lines : [...lines, held];
  }
  if (outcome === "pending" && undecided) return [undecidedInputText];
  const notice = nativeWriteNotice(outcome);
  if (notice === undefined) return [];
  return (outcome === "pending" || outcome === "unconfirmed") && held !== undefined
    ? [notice, held]
    : [notice];
}

export function heldNotice(reason: MessageDelivery["held_reason"]): string | undefined {
  if (reason === "record_unsaved")
    return "Held: the session's record of this message cannot be saved yet";
  if (reason === "behind_undecided")
    return "Held: waiting behind an earlier message the session has not confirmed";
  if (reason === "undecided_input") return undecidedInputText;
  return undefined;
}

/**
 * Whether re-sending this attempt in its OWN mode can still be promised not to deliver twice.
 *
 * A same-mode retry repeats the dedupe key of the send before it, and a repeat is recognised only
 * inside `DELIVERY_DUPLICATE_WINDOW_MS` (`insideDuplicateWindow`). Past the window nothing
 * remembers the key, and the same retry is a second delivery - the very defect this promise
 * exists to rule out.
 *
 * An attempt already recorded `duplicate` is excluded for a different reason: it reached the
 * listener and changed nothing, so there is no failure left to retry.
 *
 * So is an attempt the session answered with an error, because its Retry could not be promised
 * to arrive. The notification stream stored the first frame under that key, so it stores the
 * Retry no more than any other repeat, and a session the listener pushes to from the stream is
 * never handed it while the attempt reads as a duplicate. The dashboard cannot tell that session
 * from one whose host takes the Retry, so it points at a mode change, a new key, for both
 * (`answeredWithErrorGuidance`).
 *
 * A queued attempt needs no clause of its own: it is not `failed`. The listener took it and
 * stored it for a session that is not running, so there is nothing to retry, and a Retry would
 * store a second copy for the same session to read when it comes back.
 */
export function isSafeRetry(attempt: DeliveryOutcome, now: number = Date.now()): boolean {
  return (
    attemptOutcome(attempt) === "refused" &&
    attempt.duplicate !== true &&
    attempt.answeredWithError !== true &&
    attempt.writeReceipt == null &&
    insideDuplicateWindow(attempt.createdAt, now)
  );
}

/**
 * The guidance a failed attempt earns while a same-mode retry is still safe.
 *
 * "Retry won't deliver it twice" holds for any in-window failure but a restarted session's: if
 * the send landed, its repeat is recognised and dropped, and if it never landed there is nothing
 * to duplicate. The second clause does not. "Sending in a different mode delivers it again" is
 * only true of a send that may already have reached the recipient — a receipt timeout, a send
 * whose store the listener could not confirm, or a copy kept for a role whose forward to the
 * role's holder was never confirmed (`POSSIBLY_DELIVERED_CAUSES`) — so it is keyed on those
 * causes. It is also withheld on the mention surface, which has no mode-change button to name.
 */
export function safeRetryGuidance(surface: "card" | "mention", cause?: string | null): string {
  const safe = `Retry won't deliver it twice ${unlessRestarted}`;
  if (surface === "mention" || cause == null || !POSSIBLY_DELIVERED_CAUSES.includes(cause)) {
    return `${safe}.`;
  }
  return `${safe}; sending in a different mode delivers it again.`;
}

/**
 * The guidance an attempt the session answered with an error earns in place of a Retry: send it
 * again under a new key. On a card that is one of the mode-change actions beside it; the mention
 * surface has none, so a new comment is its new key.
 */
export function answeredWithErrorGuidance(surface: "card" | "mention"): string {
  const answered = "The session answered with an error";
  return surface === "card"
    ? `${answered}; send it in another mode instead.`
    : `${answered}; mention it in a new comment to send it again.`;
}

/**
 * The guidance a failed attempt's retry row adds to its cause, decided here once for every surface
 * that shows one: the promise to the same-mode Retry while `isSafeRetry` holds, the pointer at a
 * new key for an attempt its session answered with an error (which gets no Retry), and nothing
 * otherwise. Each sentence names a control in that row, so a surface asks only while it shows it.
 */
export function failureGuidance(
  attempt: DeliveryOutcome & { readonly error?: string | null },
  surface: "card" | "mention",
  now: number = Date.now()
): string | undefined {
  if (isSafeRetry(attempt, now)) return safeRetryGuidance(surface, attempt.error);
  if (attempt.answeredWithError === true) return answeredWithErrorGuidance(surface);
  return undefined;
}
