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

/** Whether a stop withdrew the message from the session `sessionId`. Dispatch lists attempts in
 *  ascending order and marks the message's newest attempt that names the session or, when the
 *  message's target is a role the session holds, that is queued and names no session
 *  (`recordWithdrawals` in the Go API). The mark lands on the queued attempt only when the
 *  session holds the role, which the browser does not know; otherwise it lands on the attempt
 *  that names the session. A marked attempt keeps its mark if it fails afterwards, still naming
 *  no session (the settle of a kept copy whose forward was not confirmed, `settleKeptDelivery` in
 *  the Go outbox). So the browser reads the newest attempt that names the session, or that names
 *  no session while `target`, the message's address, is a role (`deferredForRole`) and carries
 *  `withdrawn_at`, and answers whether that attempt carries `withdrawn_at`. An unmarked attempt
 *  that names no session never decides, so the attempt to the session does, and an attempt that
 *  names another session never decides. */
export function withdrawnFromSession(
  deliveries: readonly MessageDelivery[] | null | undefined,
  sessionId: string,
  target: string | null | undefined
): boolean {
  if (deliveries == null) return false;
  for (let index = deliveries.length - 1; index >= 0; index -= 1) {
    const attempt = deliveries[index];
    if (attempt === undefined) continue;
    if (
      attempt.session_id === sessionId ||
      (deferredForRole(target, attempt.session_id) && attempt.withdrawn_at != null)
    ) {
      return attempt.withdrawn_at != null;
    }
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
