import type { MessageDelivery, MessageDeliveryMode } from "../../api/types";
import {
  deferredForRole,
  deliveryMode,
  deliveryOutcomeState,
  rowAnsweredWithError,
} from "../conversation/delivery";
import type { ReplyDelivery } from "../conversation/ReplyTurn";
import type { TargetedMessageAttempt } from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

/** Whether a stop withdrew the message from the session `sessionId`: the newest attempt that names
 *  it decides, by whether it carries `withdrawn_at` (Dispatch lists attempts in ascending order).
 *  A mark does not say whose stop set it: `recordWithdrawals` (Go API) marks a queued attempt that
 *  names no session for whichever stopping session holds the role, so reading it could offer Send
 *  again on another's withdrawal; a holder's own shows only once the forward's settle names it. */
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

/** A message's delivery attempts as `TargetedMessageCard` shows them. Each names the session it
 *  reached (an agent part, drawn by `AgentName`), so an earlier attempt keeps naming that session
 *  after a role hands off; an attempt that recorded none names `targetName`. `target` is the
 *  message's address, which says whether a queued attempt that recorded no session was deferred
 *  for a role (`deferredForRole`). */
export function deliveryAttempts(
  deliveries: readonly MessageDelivery[],
  targetName: AgentPart,
  target: string | null
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => {
    const state = deliveryOutcomeState(attempt.state);
    return {
      // The route table carries `accepted_as` as a plain string; `user_turn` is the one word that
      // says the session took the message as its user's own turn, and no other reads as one.
      acceptedAs: attempt.accepted_as === "user_turn" ? "user_turn" : null,
      attempt: attempt.attempt,
      answeredWithError: rowAnsweredWithError(attempt),
      createdAt: attempt.created_at,
      // A mode the route table leaves a plain string, narrowed to the closed list the picker
      // offers; Dispatch writes no other, and the card's own default for a missing mode is Send.
      delivery: deliveryMode(attempt.delivery) ?? "steer",
      duplicate: attempt.duplicate,
      error: attempt.error,
      deferredForRole: state === "queued" && deferredForRole(target, attempt.session_id),
      state,
      targetName:
        attempt.session_id === ""
          ? targetName
          : { sessionId: attempt.session_id, storedTitle: undefined },
      withdrawnAt: attempt.withdrawn_at,
    };
  });
}

/** The Retry row a delivered reply's turn offers (`ReplyTurn`): the modes its target takes, read
 *  off the capabilities it advertises (`capabilitiesForTarget`; undefined, every capability
 *  unknown, offers each), and the write that retries it. */
export function replyRetry(
  capabilities: readonly string[] | undefined,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): NonNullable<ReplyDelivery["retry"]> {
  return {
    canAside: capabilities?.includes("aside") !== false,
    canBtw: capabilities?.includes("btw") !== false,
    canSteer: capabilities?.includes("steer") !== false,
    onRetry: retry.mutate,
    retrying: retry.isPending,
  };
}
