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
  readonly target?: string | null;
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
  retryable: boolean
): { parts: AgentPart[]; asking: boolean } {
  if (answeredBy !== undefined)
    return { parts: ["Answered by ", { actor: answeredBy }], asking: false };
  if (delivery?.withdrawnAt != null) return { parts: [withdrawnText], asking: false };
  if (delivery?.acceptedAs === "user_turn" && delivery.state !== "failed") {
    return { parts: acceptedParts(targetName, delivery.delivery), asking: false };
  }
  if (delivery?.state === "failed") {
    const cause = failedText(delivery);
    const guidance = retryable ? failureGuidance(delivery) : undefined;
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
    return { parts: ["Sending to ", targetName, ` (${MODE_LABELS[mode]})`], asking: false };
  if (mode === "btw") {
    return { parts: ["Asking ", targetName, ` (${MODE_LABELS.btw}) ·`], asking: true };
  }
  if (delivery?.duplicate === true) return { parts: [duplicateText], asking: false };
  return { parts: ["Sent to ", targetName, ` (${MODE_LABELS[mode]})`], asking: false };
}

/**
 * What stands between a stored reply and the agents it goes to: the newest attempt at each of them
 * that is not sent, in the order of their first attempts. A failed or withdrawn attempt names its
 * agent only where the reply goes to several.
 */
export function unsentParts(
  deliveries: readonly TargetedMessageAttempt[]
): readonly AgentPart[] | undefined {
  const newest = new Map<string | null | undefined, TargetedMessageAttempt>();
  for (const attempt of deliveries) newest.set(attempt.target, attempt);
  const unsent = [...newest.values()].filter(
    ({ state, withdrawnAt }) => state !== "sent" || withdrawnAt != null
  );
  if (unsent.length === 0) return undefined;
  return unsent.flatMap((attempt, index) => {
    const name = attempt.targetName ?? sessionPart(null);
    const named = newest.size > 1 && (attempt.state === "failed" || attempt.withdrawnAt != null);
    return [
      ...(index === 0 ? [] : [" · "]),
      ...(named ? [name, ": "] : []),
      ...deliveryHeadline(undefined, attempt, name, false).parts,
    ];
  });
}
