import {
  DELETED_POST_DELIVERY_ERROR,
  type DeliveryAttemptState,
} from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import type { Actor, AgentStateRow, MessageDeliveryMode } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../../theme/classes";
import { secondaryButtonBorder, textMutedOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import {
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  isSafeRetry,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  withGuidance,
} from "./delivery";
import { ReplyButton } from "./ReplyButton";
import { useTabAgents } from "./tab-values";

export function capabilitiesForTarget(
  target: string | null | undefined,
  agents: readonly Pick<AgentStateRow, "capabilities" | "roles" | "session_id">[] | undefined
): readonly string[] | undefined {
  if (target === null || target === undefined || agents === undefined) return undefined;
  if (target.startsWith("session:")) {
    const held = agents.find((agent) => `session:${agent.session_id}` === target);
    return held === undefined ? undefined : (held.capabilities ?? []);
  }
  if (target.startsWith("role:")) {
    const role = target.slice("role:".length);
    const held = agents.find((agent) => (agent.roles ?? []).includes(role));
    return held === undefined ? undefined : (held.capabilities ?? []);
  }
  return undefined;
}

export type RetryCapabilities =
  | { readonly judged: readonly string[] | undefined }
  | { readonly tabTarget: string | null | undefined };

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

export function RoleTarget({ target }: { target: string | null }): ReactNode {
  return target?.startsWith("role:") ? (
    <span className="[overflow-wrap:anywhere]">to {target}</span>
  ) : null;
}

export function takenAsUserTurn(deliveries: readonly TargetedMessageAttempt[]): boolean {
  return deliveries.at(-1)?.acceptedAs === "user_turn";
}

function failedText(
  attempt: Pick<TargetedMessageAttempt, "error" | "firstTriedAt" | "stoppedAt">
): string {
  if (attempt.error === DELETED_POST_DELIVERY_ERROR) return endedByDeleteText;
  return `Failed: ${failedSendWords(attempt.error ?? "delivery failed", {
    first_tried_at: attempt.firstTriedAt,
    stopped_at: attempt.stoppedAt,
  })}`;
}

const WITHDRAWN = "A stop withdrew this message before it ran.";

function deliveryHeadline(
  answeredBy: Actor | undefined,
  delivery: TargetedMessageAttempt | undefined,
  targetName: AgentPart,
  retryRow: boolean
): { parts: AgentPart[]; asking: boolean } {
  if (answeredBy !== undefined)
    return { parts: ["Answered by ", { actor: answeredBy }], asking: false };
  if (delivery?.withdrawnAt != null) return { parts: [WITHDRAWN], asking: false };
  if (delivery?.acceptedAs === "user_turn") {
    return {
      parts: ["Delivered to ", targetName, `'s conversation (${MODE_LABELS[delivery.delivery]})`],
      asking: false,
    };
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
    return { parts: ["Sending to ", targetName, ` (${MODE_LABELS[mode]})`], asking: false };
  if (mode === "btw") {
    return { parts: ["Asking ", targetName, ` (${MODE_LABELS.btw}) ·`], asking: true };
  }
  if (delivery?.duplicate === true) return { parts: [duplicateText], asking: false };
  return { parts: ["Sent to ", targetName, ` (${MODE_LABELS[mode]})`], asking: false };
}

function attemptSummary(attempt: TargetedMessageAttempt, targetName: AgentPart): AgentPart[] {
  if (attempt.withdrawnAt != null) return [WITHDRAWN];
  const reached = attempt.targetName ?? targetName;
  if (attempt.state === "failed") return [failedText(attempt)];
  if (attempt.state === "queued") return queuedAttemptParts(reached, attempt.keptForRole === true);
  if (attempt.duplicate === true) return [duplicateText];
  const verb = attempt.state === "pending" ? "Sending" : "Sent";
  return [`${verb} to `, reached, ` (${MODE_LABELS[attempt.delivery]})`];
}

export function DeliveryStatus({
  answeredBy,
  deliveries,
  retryRow = false,
  targetName,
}: {
  answeredBy?: Actor;
  deliveries: readonly TargetedMessageAttempt[];
  retryRow?: boolean;
  targetName: AgentPart;
}): ReactNode {
  const delivery = deliveries.at(-1);
  const headline = deliveryHeadline(answeredBy, delivery, targetName, retryRow);
  return (
    <>
      <p className={`mt-2 text-sm font-semibold [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}>
        <AgentParts parts={headline.parts} />
        {headline.asking ? <Timestamp at={delivery?.createdAt ?? ""} /> : null}
      </p>
      {deliveries.length > 1 ? (
        <div
          className={`mt-2 flex flex-col gap-1 text-xs [overflow-wrap:anywhere] ${textMutedOnSurface}`}
        >
          {deliveries.slice(0, -1).map((attempt) => (
            <span key={attempt.attempt}>
              Attempt {attempt.attempt}: <AgentParts parts={attemptSummary(attempt, targetName)} />
            </span>
          ))}
        </div>
      ) : null}
    </>
  );
}

function otherModeLabel(mode: MessageDeliveryMode, again: boolean): string {
  if (!again) return `Use ${MODE_LABELS[mode]} instead`;
  return mode === "steer" ? "Send again" : `Send again as ${MODE_LABELS[mode]}`;
}

function DeliveryModeRetry({
  children,
  description,
  onRetry,
  refusal,
  retrying,
  targetName,
}: {
  readonly children: string;
  readonly description?: string | undefined;
  readonly onRetry: () => void;
  readonly refusal: string | undefined;
  readonly retrying: boolean;
  readonly targetName: AgentPart;
}): ReactNode {
  const agentText = useAgentText(targetName);
  const reasonId = useId();
  const reason =
    refusal === undefined
      ? undefined
      : { id: reasonId, words: `${agentText.part(targetName)} ${refusal}` };
  return (
    <div>
      <div className="flex items-center max-xl:any-pointer-coarse:min-h-11">
        <Button
          aria-description={description}
          onClick={(event) => {
            armHeldClick(event);
            onRetry();
          }}
          pending={retrying}
          refused={reason}
          tabIndex={reason === undefined ? undefined : -1}
          wrap
        >
          {children}
        </Button>
      </div>
      {refusal === undefined ? null : (
        <p
          className={`mt-1 text-xs xl:any-pointer-coarse:mt-2 ${textMutedOnSurface}`}
          id={reasonId}
        >
          <AgentParts parts={[targetName, ` ${refusal}`]} />
        </p>
      )}
    </div>
  );
}

export function DeliveryRetry({
  capabilities,
  latest,
  onRetry,
  retrying,
  targetName,
}: {
  capabilities: RetryCapabilities;
  latest: TargetedMessageAttempt | undefined;
  onRetry: (delivery: MessageDeliveryMode) => void;
  retrying: boolean;
  targetName: AgentPart;
}): ReactNode {
  const tabAgents = useTabAgents();
  const taken =
    "judged" in capabilities
      ? capabilities.judged
      : capabilitiesForTarget(capabilities.tabTarget, tabAgents);
  const mode = latest?.delivery ?? "steer";
  const sameModeRetry = latest !== undefined && isSafeRetry(latest);
  const again = latest?.state === "sent" && latest.withdrawnAt == null;
  const otherModeDescription = again ? "The agent may see this again." : undefined;
  const supports: Record<MessageDeliveryMode, boolean> = {
    aside: taken?.includes("aside") !== false,
    btw: taken?.includes("btw") !== false,
    steer: taken?.includes("steer") !== false,
  };
  return (
    <div className="mt-3 flex flex-wrap gap-3 xl:any-pointer-coarse:gap-y-4">
      {!sameModeRetry ? null : (
        <DeliveryModeRetry
          onRetry={() => onRetry(mode)}
          refusal={supports[mode] ? undefined : `does not support ${MODE_LABELS[mode]}.`}
          retrying={retrying}
          targetName={targetName}
        >
          Retry
        </DeliveryModeRetry>
      )}
      {mode === "btw" ? null : (
        <DeliveryModeRetry
          description={otherModeDescription}
          onRetry={() => onRetry("btw")}
          refusal={supports.btw ? undefined : `does not support ${MODE_LABELS.btw}.`}
          retrying={retrying}
          targetName={targetName}
        >
          {otherModeLabel("btw", again)}
        </DeliveryModeRetry>
      )}
      {mode === "steer" ? null : (
        <DeliveryModeRetry
          description={otherModeDescription}
          onRetry={() => onRetry("steer")}
          refusal={
            supports.steer
              ? undefined
              : `does not support ${MODE_LABELS.steer}${supports.btw ? ` — use ${MODE_LABELS.btw}.` : "."}`
          }
          retrying={retrying}
          targetName={targetName}
        >
          {otherModeLabel("steer", again)}
        </DeliveryModeRetry>
      )}
    </div>
  );
}

interface TargetedMessageCardProps {
  readonly answeredBy?: Actor;
  readonly body: ReactNode;
  readonly capabilities: RetryCapabilities;
  readonly current?: boolean;
  readonly deleted: PostDeletion | null;
  readonly deliveries: readonly TargetedMessageAttempt[];
  readonly header: ReactNode;
  readonly onReply?: () => void;
  readonly onRetry?: (delivery: MessageDeliveryMode) => void;
  readonly replyDisabled?: boolean;
  readonly register?: DwellRef;
  readonly retrying?: boolean;
  readonly targetName: AgentPart;
  readonly thread?: ReactNode;
  readonly turnID: string;
}

export function TargetedMessageCard({
  answeredBy,
  body,
  capabilities,
  current = false,
  deleted,
  deliveries,
  header,
  onReply,
  onRetry,
  register,
  replyDisabled = false,
  retrying = false,
  targetName,
  thread,
  turnID,
}: TargetedMessageCardProps): ReactNode {
  const retry =
    answeredBy === undefined && !takenAsUserTurn(deliveries) && resendable(deleted)
      ? onRetry
      : undefined;
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`my-2 rounded-lg border p-3 ${surfaceMutedHoverBg} ${secondaryButtonBorder}`}
      data-turn={turnID}
      ref={register}
    >
      <div className="flex gap-3">
        {header}
        <div className="min-w-0 flex-1">{body}</div>
        {onReply === undefined || deleted !== null ? null : (
          <ReplyButton className="self-start" disabled={replyDisabled} onClick={onReply} />
        )}
      </div>
      <DeliveryStatus
        answeredBy={answeredBy}
        deliveries={deliveries}
        retryRow={retry !== undefined}
        targetName={targetName}
      />
      {retry === undefined ? null : (
        <DeliveryRetry
          capabilities={capabilities}
          latest={deliveries.at(-1)}
          onRetry={retry}
          retrying={retrying}
          targetName={targetName}
        />
      )}
      {thread}
    </li>
  );
}
