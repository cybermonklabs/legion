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

export function deliveryOutcome(
  row: MessageDelivery
): DeliveryOutcome & Pick<MessageDelivery, "error"> {
  return {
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
  if (latest.acceptedAs === "user_turn" && latest.writeReceipt == null) return "legacy-accepted";
  if (latest.writeReceiptExpiredAt != null) return "unconfirmed";
  if (latest.state === "failed") return "refused";
  if (latest.writeReceipt === "pending") return "pending";
  if (latest.state === "queued") return "queued";
  if (latest.state === "pending") return "sending";
  return "sent";
}

export function acceptedAsUserTurn(
  attempts: readonly Pick<DeliveryOutcome, "acceptedAs">[]
): boolean {
  return attempts.at(-1)?.acceptedAs === "user_turn";
}

export const nativeWrittenText = "Delivered to the session's conversation.";

const waitingText = "Waiting for the session to confirm a transcript write or store a reply.";

export function nativeWriteNotice(outcome: AttemptOutcome): string | undefined {
  if (outcome === "written") return nativeWrittenText;
  if (outcome === "pending") return waitingText;
  if (outcome === "unconfirmed")
    return "Not delivered: the session ended without confirming a transcript write or storing a reply. It may still arrive if the session resumes. You can send a new message, including to a new session; if this session resumes, both messages may arrive.";
  return undefined;
}

export const notYetKnownText =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";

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

export function shownReplies<
  Reply extends Pick<Message, "author" | "body" | "deliveries" | "id" | "in_reply_to">,
>(read: { readonly message: Reply; readonly replies?: readonly Reply[] | null }): Reply[] {
  const replies = read.replies ?? [];
  const byId = new Map<string, Reply>([read.message, ...replies].map((item) => [item.id, item]));
  return replies.filter((reply) => !replacedMovedReply(reply, byId.get(reply.in_reply_to ?? "")));
}

const undecidedInputText =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";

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

export function isSafeRetry(attempt: DeliveryOutcome, now: number = Date.now()): boolean {
  return (
    attemptOutcome(attempt) === "refused" &&
    attempt.duplicate !== true &&
    attempt.answeredWithError !== true &&
    attempt.writeReceipt == null &&
    insideDuplicateWindow(attempt.createdAt, now)
  );
}

export function safeRetryGuidance(surface: "card" | "mention", cause?: string | null): string {
  const safe = `Retry won't deliver it twice ${unlessRestarted}`;
  if (surface === "mention" || cause == null || !POSSIBLY_DELIVERED_CAUSES.includes(cause)) {
    return `${safe}.`;
  }
  return `${safe}; sending in a different mode delivers it again.`;
}

export function answeredWithErrorGuidance(surface: "card" | "mention"): string {
  const answered = "The session answered with an error";
  return surface === "card"
    ? `${answered}; send it in another mode instead.`
    : `${answered}; mention it in a new comment to send it again.`;
}

export function failureGuidance(
  attempt: DeliveryOutcome & { readonly error?: string | null },
  surface: "card" | "mention",
  now: number = Date.now()
): string | undefined {
  if (isSafeRetry(attempt, now)) return safeRetryGuidance(surface, attempt.error);
  if (attempt.answeredWithError === true) return answeredWithErrorGuidance(surface);
  return undefined;
}
