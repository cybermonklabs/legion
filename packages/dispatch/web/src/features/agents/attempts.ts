import type { MessageDelivery } from "../../api/types";
import { deliveryMode, deliveryOutcome } from "../conversation/delivery";
import type { TargetedMessageAttempt } from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

/** Whether a Stop withdrew the message from this session: its latest attempt to the session holds
 *  a withdrawal and no stored reply. Dispatch lists attempts in ascending order, and only the
 *  latest one to this session can mark the message. A reply means the Send reached the session,
 *  so it wins over a withdrawal an older writer left beside it, as `attemptOutcome` reads it. */
export function withdrawnFromSession(
  deliveries: readonly MessageDelivery[] | null | undefined,
  sessionId: string
): boolean {
  if (deliveries == null) return false;
  for (let index = deliveries.length - 1; index >= 0; index -= 1) {
    const attempt = deliveries[index];
    if (attempt?.session_id === sessionId) {
      return attempt.withdrawn_at != null && attempt.reply_id == null;
    }
  }
  return false;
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
