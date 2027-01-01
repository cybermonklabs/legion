import {
  DELETED_POST_DELIVERY_ERROR,
  type DeliveryAttemptState,
} from "@legion/contracts/dispatch-api-constants";

import type { Actor, MessageDeliveryMode } from "../../api/types";
import { type AgentPart, sessionPart } from "../refs/AgentName";
import {
  acceptedParts,
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  MODE_LABELS,
  queuedAttemptParts,
  unacceptedParts,
  withdrawnText,
  withGuidance,
} from "./delivery";

export interface TargetedMessageAttempt {
  readonly acceptedAs?: "user_turn" | null;
  readonly attempt: number;
  readonly answeredWithError?: boolean;
  readonly createdAt: string;
  readonly delivery: MessageDeliveryMode;
  readonly duplicate?: boolean;
  readonly error?: string | null;
  readonly firstTriedAt?: string | undefined;
  readonly keptForRole?: boolean;
  readonly neverTried?: boolean;
  readonly state: DeliveryAttemptState;
  readonly stoppedAt?: string | undefined;
  readonly targetName?: AgentPart;
  readonly withdrawnAt?: string | null;
}

export function failedText(
  attempt: Pick<TargetedMessageAttempt, "error" | "firstTriedAt" | "stoppedAt">
): string {
  if (attempt.error === DELETED_POST_DELIVERY_ERROR) return endedByDeleteText;
  return `Failed: ${failedSendWords(attempt.error ?? "delivery failed", {
    first_tried_at: attempt.firstTriedAt,
    stopped_at: attempt.stoppedAt,
  })}`;
}

export function deliveryHeadline(
  answeredBy: Actor | undefined,
  delivery: TargetedMessageAttempt | undefined,
  targetName: AgentPart,
  retryRow: boolean
): { parts: AgentPart[]; asking: boolean } {
  if (answeredBy !== undefined)
    return { parts: ["Answered by ", { actor: answeredBy }], asking: false };
  if (delivery?.withdrawnAt != null) return { parts: [withdrawnText], asking: false };
  if (delivery?.acceptedAs === "user_turn" && delivery.state !== "failed") {
    return { parts: acceptedParts(targetName, delivery.delivery), asking: false };
  }
  if (delivery?.state === "failed") {
    const cause = failedText(delivery);
    const guidance = retryRow ? failureGuidance(delivery, "card") : undefined;
    return {
      parts: [guidance === undefined ? cause : withGuidance(cause, guidance)],
      asking: false,
    };
  }
  if (delivery?.state === "queued") {
    return {
      parts: queuedAttemptParts(targetName, delivery.keptForRole === true),
      asking: false,
    };
  }
  const mode = delivery?.delivery ?? "steer";
  if (delivery?.state === "pending")
    return { parts: unacceptedParts(targetName, mode, "pending"), asking: false };
  if (mode === "btw") {
    return { parts: ["Asking ", targetName, ` (${MODE_LABELS.btw}) ·`], asking: true };
  }
  if (delivery?.duplicate === true) return { parts: [duplicateText], asking: false };
  return { parts: ["Sent to ", targetName, ` (${MODE_LABELS[mode]})`], asking: false };
}

export function unsentParts(
  deliveries: readonly TargetedMessageAttempt[]
): readonly AgentPart[] | undefined {
  const latest = deliveries.at(-1);
  if (latest === undefined || (latest.state === "sent" && latest.withdrawnAt == null)) {
    return undefined;
  }
  return deliveryHeadline(undefined, latest, latest.targetName ?? sessionPart(null), false).parts;
}
