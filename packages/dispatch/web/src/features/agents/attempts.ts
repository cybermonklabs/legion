import type { MessageDelivery } from "../../api/types";
import {
  type DeliveryOutcome,
  deliveryMode,
  deliveryOutcomeState,
  rowAnsweredWithError,
} from "../conversation/delivery";
import type { TargetedMessageAttempt } from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

/** Dispatch lists attempts in ascending order. Only the latest one to this session can mark the message. */
export function withdrawnFromSession(
  deliveries: readonly MessageDelivery[] | null | undefined,
  sessionId: string
): boolean {
  if (deliveries == null) return false;
  for (let index = deliveries.length - 1; index >= 0; index -= 1) {
    const attempt = deliveries[index];
    if (attempt?.session_id === sessionId) return attempt.withdrawn_at != null;
  }
  return false;
}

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
    replyId: row.reply_id,
    state: deliveryOutcomeState(row.state),
    withdrawnAt: row.withdrawn_at,
    writeReceipt: row.write_receipt,
    writeReceiptExpiredAt: row.write_receipt_expired_at,
  };
}

/** A message's delivery attempts as `TargetedMessageCard` shows them. Each names the session it
 *  reached (an agent part, drawn by `AgentName`), so an earlier attempt keeps naming that session
 *  after a role hands off; an attempt that recorded none names `targetName`. Shared by an agent
 *  card's conversation and by a broadcast's recipient list, so a delivery reads the same
 *  wherever it is shown. */
export function deliveryAttempts(
  deliveries: readonly MessageDelivery[],
  targetName: AgentPart
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => ({
    ...deliveryOutcome(attempt),
    attempt: attempt.attempt,
    // A mode the route table leaves a plain string, narrowed to the closed list the picker
    // offers; Dispatch writes no other, and the card's own default for a missing mode is Send.
    delivery: deliveryMode(attempt.delivery) ?? "steer",
    targetName:
      attempt.session_id === ""
        ? targetName
        : { sessionId: attempt.session_id, storedTitle: undefined },
  }));
}
