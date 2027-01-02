import type { Actor, MessageDeliveryMode } from "@legion/contracts";
import {
  DELETED_POST_DELIVERY_ERROR,
  type DeferredBy,
  type DeliveryAttemptState,
  type WriteReceipt,
} from "@legion/contracts/dispatch-api-constants";
import { type AgentPart, sessionPart } from "../refs/AgentName";
import {
  acceptedParts,
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  MODE_LABELS,
  queuedAttemptParts,
  takenFailureText,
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
  readonly deferredBy?: DeferredBy | null | undefined;
  readonly deferredForRole?: boolean;
  readonly neverTried?: boolean;
  readonly state: DeliveryAttemptState;
  readonly stoppedAt?: string | undefined;
  readonly target?: string | null;
  readonly targetName?: AgentPart;
  readonly withdrawnAt?: string | null;
  readonly writeReceipt?: WriteReceipt | null;
}

type AttemptWords = Omit<TargetedMessageAttempt, "attempt" | "createdAt"> & {
  readonly awaitsAccept?: boolean;
};

export function failedText(
  attempt: Pick<
    TargetedMessageAttempt,
    "acceptedAs" | "answeredWithError" | "error" | "firstTriedAt" | "stoppedAt"
  >
): string {
  if (attempt.error === DELETED_POST_DELIVERY_ERROR) return endedByDeleteText;
  const taken = attempt.acceptedAs === "user_turn" ? takenFailureText(attempt) : undefined;
  return (
    taken ??
    `Failed: ${failedSendWords(attempt.error ?? "delivery failed", {
      first_tried_at: attempt.firstTriedAt,
      stopped_at: attempt.stoppedAt,
    })}`
  );
}

export function attemptParts(attempt: AttemptWords, targetName: AgentPart): AgentPart[] {
  if (attempt.withdrawnAt != null) return [withdrawnText];
  if (attempt.state === "failed") return [failedText(attempt)];
  if (attempt.acceptedAs === "user_turn")
    return acceptedParts(targetName, attempt.delivery, attempt.writeReceipt);
  if (attempt.state === "queued")
    return queuedAttemptParts(targetName, attempt.deferredForRole === true, attempt.deferredBy);
  if (attempt.state === "sent" && attempt.duplicate === true) return [duplicateText];
  const verb = attempt.state === "pending" ? "Sending" : "Sent";
  const waits = attempt.state === "sent" && attempt.awaitsAccept === true;
  return [
    `${verb} to `,
    targetName,
    ` (${MODE_LABELS[attempt.delivery]})${waits ? ", not yet accepted" : ""}`,
  ];
}

export function deliveryHeadline(
  answeredBy: Actor | undefined,
  delivery: TargetedMessageAttempt | undefined,
  targetName: AgentPart,
  retryable: boolean
): { parts: AgentPart[]; asking: boolean } {
  if (answeredBy !== undefined)
    return { parts: ["Answered by ", { actor: answeredBy }], asking: false };
  if (delivery === undefined)
    return { parts: attemptParts({ delivery: "steer", state: "sent" }, targetName), asking: false };
  const stands = delivery.withdrawnAt == null;
  if (stands && delivery.state === "sent" && delivery.delivery === "btw") {
    return { parts: ["Asking ", targetName, ` (${MODE_LABELS.btw}) ·`], asking: true };
  }
  const guidance = stands && retryable ? failureGuidance(delivery) : undefined;
  return {
    parts:
      guidance === undefined
        ? attemptParts(delivery, targetName)
        : [withGuidance(failedText(delivery), guidance)],
    asking: false,
  };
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
