import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import type { Actor, AgentStateRow, MessageDeliveryMode } from "../../api/types";
import { armHeldClick, refusedFor } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../../theme/classes";
import { secondaryButtonBorder, textMutedOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import { Avatar } from "./Avatar";
import {
  duplicateText,
  isSafeRetry,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  withdrawnText,
} from "./delivery";
import { deliveryHeadline, failedText, type TargetedMessageAttempt } from "./delivery-headline";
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

export function RoleTarget({ target }: { target: string | null }): ReactNode {
  return target?.startsWith("role:") ? (
    <span className="[overflow-wrap:anywhere]">to {target}</span>
  ) : null;
}

export function takenAsUserTurn(deliveries: readonly TargetedMessageAttempt[]): boolean {
  return deliveries.at(-1)?.acceptedAs === "user_turn";
}

function attemptSummary(attempt: TargetedMessageAttempt, targetName: AgentPart): AgentPart[] {
  if (attempt.withdrawnAt != null) return [withdrawnText];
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
          {...refusedFor(reason)}
          wrap
        >
          {children}
        </Button>
      </div>
      {refusal === undefined ? null : (
        <p className={`mt-1 text-xs any-pointer-coarse:mt-2 ${textMutedOnSurface}`} id={reasonId}>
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

interface TargetedMessageProps {
  readonly answeredBy?: Actor;
  readonly author?: Actor;
  readonly capabilities: RetryCapabilities;
  readonly children: ReactNode;
  readonly deleted: PostDeletion | null;
  readonly deliveries: readonly TargetedMessageAttempt[];
  readonly onReply?: () => void;
  readonly onRetry?: (delivery: MessageDeliveryMode) => void;
  readonly replyDisabled?: boolean;
  readonly retrying?: boolean;
  readonly targetName: AgentPart;
}

export function TargetedMessageCard({
  children,
  current = false,
  register,
  turnID,
}: {
  readonly children: ReactNode;
  readonly current?: boolean;
  readonly register?: DwellRef;
  readonly turnID: string;
}): ReactNode {
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`my-2 rounded-lg border p-3 ${surfaceMutedHoverBg} ${secondaryButtonBorder}`}
      data-turn={turnID}
      ref={register}
    >
      {children}
    </li>
  );
}

export function TargetedMessage({
  answeredBy,
  author,
  capabilities,
  children,
  deleted,
  deliveries,
  onReply,
  onRetry,
  replyDisabled = false,
  retrying = false,
  targetName,
}: TargetedMessageProps): ReactNode {
  const retry =
    answeredBy === undefined && !takenAsUserTurn(deliveries) && resendable(deleted)
      ? onRetry
      : undefined;
  return (
    <>
      <div className="flex gap-3">
        {author === undefined ? null : <Avatar actor={author} />}
        <div className="min-w-0 flex-1">{children}</div>
        {onReply === undefined || deleted !== null ? null : (
          <ReplyButton disabled={replyDisabled} onClick={onReply} />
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
    </>
  );
}
