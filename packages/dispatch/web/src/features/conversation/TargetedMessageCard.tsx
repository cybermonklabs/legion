import {
  DELIVERY_CAPABILITIES,
  type DeliveryAttemptState,
} from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { Actor, AgentStateRow, MessageDeliveryMode } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../../theme/classes";
import { secondaryButtonBorder, textMutedOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import { Avatar } from "./Avatar";
import {
  duplicateText,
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
  retryable,
  targetName,
}: {
  answeredBy?: Actor;
  deliveries: readonly TargetedMessageAttempt[];
  retryable: boolean;
  targetName: AgentPart;
}): ReactNode {
  const delivery = deliveries.at(-1);
  const headline = deliveryHeadline(answeredBy, delivery, targetName, retryable);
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
            <span key={`${attempt.target} ${attempt.attempt}`}>
              Attempt {attempt.attempt}: <AgentParts parts={attemptSummary(attempt, targetName)} />
            </span>
          ))}
        </div>
      ) : null}
    </>
  );
}

export function takesMode(
  capabilities: readonly string[] | undefined,
  mode: MessageDeliveryMode
): boolean {
  return capabilities?.includes(mode) !== false;
}

function resendLabel(mode: MessageDeliveryMode, used: MessageDeliveryMode, again: boolean): string {
  if (!again) return `Use ${MODE_LABELS[mode]} instead`;
  return mode === used ? "Send again" : `Send again as ${MODE_LABELS[mode]}`;
}

/**
 * A button for each mode but `used`. Once the recipient has the post, another send is a second one,
 * so the buttons say "Send again" and `used` is offered too, first. An attempt a stop withdrew stays
 * `sent`, and the recipient never ran it: its own mode has the Retry of a failed one.
 */
export function ResendModes({
  capabilities,
  onRetry,
  retrying,
  state,
  targetName,
  used,
  variant,
  withdrawn,
}: {
  capabilities: readonly string[] | undefined;
  onRetry: (delivery: MessageDeliveryMode) => void;
  retrying: boolean;
  state: DeliveryAttemptState | undefined;
  targetName: AgentPart;
  used: MessageDeliveryMode;
  variant: "link" | "secondary";
  withdrawn: boolean;
}): ReactNode {
  const again = state === "sent" && !withdrawn;
  const others = DELIVERY_CAPABILITIES.filter((mode) => mode !== used);
  return (again ? [used, ...others] : others).map((mode) => (
    <div key={mode}>
      <Button
        {...heldPress(retrying, () => onRetry(mode))}
        aria-description={again ? "The agent may see this again." : undefined}
        pending={retrying}
        refused={
          takesMode(capabilities, mode) ? undefined : `${MODE_LABELS[mode]} is not supported here`
        }
        variant={variant}
      >
        {resendLabel(mode, used, again)}
      </Button>
      {takesMode(capabilities, mode) ? null : (
        <p className={`mt-1 text-xs any-pointer-coarse:mt-3 ${textMutedOnSurface}`}>
          <AgentParts
            parts={[
              targetName,
              ` does not support ${MODE_LABELS[mode]}`,
              mode === "steer" && takesMode(capabilities, "btw")
                ? ` — use ${MODE_LABELS.btw}.`
                : ".",
            ]}
          />
        </p>
      )}
    </div>
  ));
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
  const withdrawn = latest?.withdrawnAt != null;
  return (
    <div className="mt-3 flex flex-wrap gap-3">
      {latest?.state !== "failed" && !withdrawn ? null : (
        <div>
          <Button
            {...heldPress(retrying, () => onRetry(mode))}
            pending={retrying}
            refused={
              takesMode(taken, mode) ? undefined : `${MODE_LABELS[mode]} is not supported here`
            }
          >
            Retry
          </Button>
          {takesMode(taken, mode) ? null : (
            <p className={`mt-1 text-xs any-pointer-coarse:mt-3 ${textMutedOnSurface}`}>
              <AgentParts parts={[targetName, ` does not support ${MODE_LABELS[mode]}.`]} />
            </p>
          )}
        </div>
      )}
      <ResendModes
        capabilities={taken}
        onRetry={onRetry}
        retrying={retrying}
        state={latest?.state}
        targetName={targetName}
        used={mode}
        variant="secondary"
        withdrawn={withdrawn}
      />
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
        retryable={retry !== undefined}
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
