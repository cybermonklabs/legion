import type { CommentDelivery, MessageDeliveryMode } from "../../api/types";
import {
  deliveryMode,
  deliveryOutcomeState,
  keptForRole,
  rowAnsweredWithError,
} from "../conversation/delivery";
import type { ReplyDelivery } from "../conversation/ReplyTurn";
import type {
  RetryCapabilities,
  TargetedMessageAttempt,
} from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

/** Dispatch lists attempts in ascending order. Only the latest one to this session can mark the
 *  post. */
export function withdrawnFromSession(
  deliveries: readonly CommentDelivery[] | null | undefined,
  sessionId: string
): boolean {
  if (deliveries == null) return false;
  for (let index = deliveries.length - 1; index >= 0; index -= 1) {
    const attempt = deliveries[index];
    if (attempt?.session_id === sessionId) return attempt.withdrawn_at != null;
  }
  return false;
}

/** One delivery attempt as either record spells it: a comment's, which names its own target, or
 *  a broadcast copy's as the broadcast route answers it, which does not. */
type StoredAttempt = Pick<
  CommentDelivery,
  "attempt" | "created_at" | "delivery" | "duplicate" | "envelope_id" | "error" | "state"
> & {
  readonly accepted_as?: string | null;
  readonly session_id: string | null;
  readonly target?: string;
  readonly withdrawn_at?: string | null;
};

/** A post's delivery attempts as `TargetedMessageCard` shows them. Each names the session it
 *  reached (an agent part, drawn by `AgentName`), so an earlier attempt keeps naming that session
 *  after a role hands off; an attempt that recorded none names `targetName`. An attempt's target,
 *  its own or else `target`, says whether a queued attempt that recorded no session was kept for
 *  a role (`keptForRole`). */
export function deliveryAttempts(
  deliveries: readonly StoredAttempt[],
  targetName: AgentPart,
  target?: string | null
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => {
    const state = deliveryOutcomeState(attempt.state);
    const sessionId = attempt.session_id ?? "";
    return {
      // The route table carries `accepted_as` as a plain string; `user_turn` is the one word that
      // says the session took the post as its user's own turn, and no other reads as one.
      acceptedAs: attempt.accepted_as === "user_turn" ? "user_turn" : null,
      attempt: attempt.attempt,
      answeredWithError: rowAnsweredWithError(attempt),
      createdAt: attempt.created_at,
      // A mode the route table leaves a plain string, narrowed to the closed list the picker
      // offers; Dispatch writes no other, and the card's own default for a missing mode is Send.
      delivery: deliveryMode(attempt.delivery) ?? "steer",
      duplicate: attempt.duplicate,
      error: attempt.error,
      keptForRole: state === "queued" && keptForRole(attempt.target ?? target, sessionId),
      state,
      targetName: sessionId === "" ? targetName : { sessionId, storedTitle: undefined },
      withdrawnAt: attempt.withdrawn_at,
    };
  });
}

/** The Retry row a delivered reply's turn offers (`ReplyTurn`): what it judges its target's modes
 *  by (`RetryCapabilities`), and the write that retries it. */
export function replyRetry(
  capabilities: RetryCapabilities,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): NonNullable<ReplyDelivery["retry"]> {
  return { capabilities, onRetry: retry.mutate, retrying: retry.isPending };
}
