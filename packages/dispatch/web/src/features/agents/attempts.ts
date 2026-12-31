import { sendNeverTried } from "@legion/contracts/dispatch-api-constants";

import type { MessageDelivery, MessageDeliveryMode } from "../../api/types";
import {
  deferredForRole,
  deliveryMode,
  deliveryOutcomeState,
  rowAnsweredWithError,
} from "../conversation/delivery";
import type { TargetedMessageAttempt } from "../conversation/delivery-headline";
import type { ReplyDelivery } from "../conversation/ReplyTurn";
import type { RetryCapabilities } from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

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

export function deliveryAttempts(
  deliveries: readonly MessageDelivery[],
  targetName: AgentPart,
  target: string | null
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => {
    const state = deliveryOutcomeState(attempt.state);
    return {
      acceptedAs: attempt.accepted_as === "user_turn" ? "user_turn" : null,
      attempt: attempt.attempt,
      answeredWithError: rowAnsweredWithError(attempt),
      createdAt: attempt.created_at,
      delivery: deliveryMode(attempt.delivery) ?? "steer",
      duplicate: attempt.duplicate,
      error: attempt.error,
      firstTriedAt: attempt.first_tried_at,
      neverTried: sendNeverTried(attempt),
      deferredForRole: state === "queued" && deferredForRole(target, attempt.session_id),
      state,
      stoppedAt: attempt.stopped_at,
      targetName:
        attempt.session_id === ""
          ? targetName
          : { sessionId: attempt.session_id, storedTitle: undefined },
      withdrawnAt: attempt.withdrawn_at,
    };
  });
}

export function replyRetry(
  capabilities: RetryCapabilities,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): NonNullable<ReplyDelivery["retry"]> {
  return { capabilities, onRetry: retry.mutate, retrying: retry.isPending };
}
