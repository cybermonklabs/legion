import type { MessageDelivery, MessageDeliveryMode } from "../../api/types";
import { attemptOutcome, deliveryOutcome } from "../conversation/attempt-outcome";
import type { TargetedMessageAttempt } from "../conversation/DeliveryStatus";
import { deliveryMode, keptForRole } from "../conversation/delivery";
import type { ReplyDelivery } from "../conversation/ReplyTurn";
import type { RetryCapabilities } from "../conversation/TargetedMessageCard";
import type { AgentPart } from "../refs/AgentName";

export function latestAttemptTo(
  message: {
    readonly deliveries?: readonly MessageDelivery[] | null;
    readonly target: string | null;
  },
  sessionId: string
): MessageDelivery | undefined {
  const deliveries = message.deliveries ?? [];
  const addressed = message.target === `session:${sessionId}`;
  for (let index = deliveries.length - 1; index >= 0; index -= 1) {
    const attempt = deliveries[index];
    if (attempt === undefined) continue;
    if (attempt.session_id === sessionId || (addressed && attempt.session_id === "")) {
      return attempt;
    }
  }
  return undefined;
}

export function withdrawnFromSession(
  message: Parameters<typeof latestAttemptTo>[0],
  sessionId: string
): boolean {
  const latest = latestAttemptTo(message, sessionId);
  return latest !== undefined && attemptOutcome(deliveryOutcome(latest)) === "withdrawn";
}

export function deliveryAttempts(
  deliveries: readonly MessageDelivery[],
  targetName: AgentPart,
  target: string | null,
  liveAgents?: readonly { readonly session_id: string }[]
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => {
    const outcome = deliveryOutcome(attempt);
    return {
      ...outcome,
      attempt: attempt.attempt,
      sessionGone:
        liveAgents !== undefined &&
        !liveAgents.some((agent) => agent.session_id === attempt.session_id),
      delivery: deliveryMode(attempt.delivery) ?? "steer",
      keptForRole: outcome.state === "queued" && keptForRole(target, attempt.session_id),
      targetName:
        attempt.session_id === ""
          ? targetName
          : { sessionId: attempt.session_id, storedTitle: undefined },
    };
  });
}

export function replyRetry(
  capabilities: RetryCapabilities,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): NonNullable<ReplyDelivery["retry"]> {
  return { capabilities, onRetry: retry.mutate, retrying: retry.isPending };
}
