import type { Message, MessageDelivery, MessageDeliveryMode } from "@legion/contracts";
import { sendNeverTried } from "@legion/contracts/dispatch-api-constants";
import {
  deferredForRole,
  deliveryMode,
  deliveryOutcomeState,
  rowAnsweredWithError,
} from "../conversation/delivery";
import { failedText, type TargetedMessageAttempt } from "../conversation/delivery-headline";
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

export function latestAttempt(source: Message, sessionId: string): MessageDelivery | undefined {
  return source.deliveries
    ?.filter((tried) => tried.session_id === sessionId || tried.session_id === "")
    .at(-1);
}

export function failedSend(source: Message, latest: MessageDelivery): string | undefined {
  if (latest.state !== "failed" || latest.withdrawn_at != null) return undefined;
  const accepted = latest.accepted_as === "user_turn";
  if (!accepted && (source.author.kind !== "user" || latest.reply_id != null)) return undefined;
  const [attempt] = deliveryAttempts([latest], "", source.target);
  return attempt === undefined ? undefined : failedText(attempt);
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
      deferredBy: attempt.deferred_by,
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
