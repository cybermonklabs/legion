import type { CommentDelivery, MessageDeliveryMode } from "@legion/contracts";
import { sendNeverTried, type WriteReceipt } from "@legion/contracts/dispatch-api-constants";
import type { AgentComment } from "../../api/read-shapes";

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

export function latestAttempt(
  source: AgentComment,
  sessionId: string
): CommentDelivery | undefined {
  const attempts = source.deliveries ?? [];
  const targets = new Set(
    attempts
      .filter((tried) => tried.session_id === sessionId || tried.target === `session:${sessionId}`)
      .map((tried) => tried.target)
  );
  return attempts
    .filter(
      (tried) =>
        tried.session_id === sessionId ||
        ((tried.session_id ?? "") === "" && (targets.size === 0 || targets.has(tried.target)))
    )
    .at(-1);
}

export function failedSend(source: AgentComment, latest: CommentDelivery): string | undefined {
  if (latest.state !== "failed" || latest.withdrawn_at != null) return undefined;
  const accepted = latest.accepted_as === "user_turn";
  if (!accepted && (source.author.kind !== "user" || latest.reply_id != null)) return undefined;
  const [attempt] = deliveryAttempts([latest], "");
  return attempt === undefined ? undefined : failedText(attempt);
}

type StoredAttempt = Pick<
  CommentDelivery,
  | "attempt"
  | "created_at"
  | "deferred_by"
  | "delivery"
  | "duplicate"
  | "envelope_id"
  | "error"
  | "first_tried_at"
  | "state"
  | "stopped_at"
> & {
  readonly accepted_as?: string | null;
  readonly session_id: string | null;
  readonly target?: string;
  readonly withdrawn_at?: string | null;
  readonly write_receipt?: WriteReceipt | null;
};

export function deliveryAttempts(
  deliveries: readonly StoredAttempt[],
  targetName: AgentPart,
  target?: string | null
): TargetedMessageAttempt[] {
  return deliveries.map((attempt) => {
    const state = deliveryOutcomeState(attempt.state);
    const sessionId = attempt.session_id ?? "";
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
      deferredForRole: state === "queued" && deferredForRole(attempt.target ?? target, sessionId),
      state,
      stoppedAt: attempt.stopped_at,
      target: attempt.target ?? target,
      targetName: sessionId === "" ? targetName : { sessionId, storedTitle: undefined },
      withdrawnAt: attempt.withdrawn_at,
      writeReceipt: attempt.write_receipt,
    };
  });
}

export function replyRetry(
  capabilities: RetryCapabilities,
  retry: { readonly mutate: (delivery: MessageDeliveryMode) => void; readonly isPending: boolean }
): NonNullable<ReplyDelivery["retry"]> {
  return { capabilities, onRetry: retry.mutate, retrying: retry.isPending };
}
