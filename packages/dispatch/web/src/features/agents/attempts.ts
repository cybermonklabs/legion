import type { MessageDelivery, MessageDeliveryMode } from "../../api/types";
import {
  deliveryMode,
  deliveryOutcomeState,
  keptForRole,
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

/** A message's delivery attempts as `TargetedMessageCard` shows them. Each names the session it
 *  reached (an agent part, drawn by `AgentName`), so an earlier attempt keeps naming that session
 *  after a role hands off; an attempt that recorded none names `targetName`. `target` is the
 *  message's address, which says whether a queued attempt that recorded no session was kept for
 *  a role (`keptForRole`). Shared by an agent card's conversation and by a broadcast's recipient
 *  list, so a delivery reads the same wherever it is shown. */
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
      keptForRole: state === "queued" && keptForRole(target, attempt.session_id),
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
 *  unknown, offers each), and the write that retries it. Shared by an agent card's thread and by
 *  the Conversation's, so a reply offers the same modes wherever it is shown. */
export function replyRetry(
  capabilities: readonly string[] | undefined,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): {
  readonly canAside: boolean;
  readonly canBtw: boolean;
  readonly canSteer: boolean;
  readonly onRetry: (delivery: MessageDeliveryMode) => void;
  readonly retrying: boolean;
} {
  return {
    canAside: capabilities?.includes("aside") !== false,
    canBtw: capabilities?.includes("btw") !== false,
    canSteer: capabilities?.includes("steer") !== false,
    onRetry: retry.mutate,
    retrying: retry.isPending,
  };
}
