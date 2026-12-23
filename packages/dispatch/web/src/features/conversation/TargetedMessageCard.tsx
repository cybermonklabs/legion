import type { ReactNode } from "react";

import type { Actor, AgentStateRow, MessageDeliveryMode } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { surfaceMutedHoverBg } from "../../theme/classes";
import {
  secondaryButtonBorder,
  secondaryButtonText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { type AgentPart, AgentParts } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import { acceptedAsUserTurn, isSafeRetry } from "./attempt-outcome";
import { DeliveryStatus, type TargetedMessageAttempt } from "./DeliveryStatus";
import { MODE_LABELS, resendable } from "./delivery";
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
  if (latest !== undefined && acceptedAsUserTurn([latest])) return null;
  const taken =
    "judged" in capabilities
      ? capabilities.judged
      : capabilitiesForTarget(capabilities.tabTarget, tabAgents);
  const mode = latest?.delivery ?? "steer";
  const sameModeRetry = latest !== undefined && isSafeRetry(latest);
  const supports: Record<MessageDeliveryMode, boolean> = {
    aside: taken?.includes("aside") !== false,
    btw: taken?.includes("btw") !== false,
    steer: taken?.includes("steer") !== false,
  };
  return (
    <div className="mt-3 flex flex-wrap gap-3">
      {!sameModeRetry ? null : (
        <div>
          <button
            className={`min-h-11 rounded-lg border px-3 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText}`}
            disabled={!supports[mode]}
            {...heldPress(retrying, () => onRetry(mode))}
            type="button"
          >
            Retry
          </button>
          {supports[mode] ? null : (
            <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
              <AgentParts parts={[targetName, ` does not support ${MODE_LABELS[mode]}.`]} />
            </p>
          )}
        </div>
      )}
      {mode === "btw" ? null : (
        <div>
          <button
            className={`min-h-11 rounded-lg border px-3 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText}`}
            disabled={!supports.btw}
            {...heldPress(retrying, () => onRetry("btw"))}
            type="button"
          >
            Use {MODE_LABELS.btw} instead
          </button>
          {supports.btw ? null : (
            <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
              <AgentParts parts={[targetName, ` does not support ${MODE_LABELS.btw}.`]} />
            </p>
          )}
        </div>
      )}
      {mode === "steer" ? null : (
        <div>
          <button
            className={`min-h-11 rounded-lg border px-3 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText}`}
            disabled={!supports.steer}
            {...heldPress(retrying, () => onRetry("steer"))}
            type="button"
          >
            Use {MODE_LABELS.steer} instead
          </button>
          {supports.steer ? null : (
            <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
              <AgentParts
                parts={[
                  targetName,
                  ` does not support ${MODE_LABELS.steer}`,
                  supports.btw ? ` — use ${MODE_LABELS.btw}.` : ".",
                ]}
              />
            </p>
          )}
        </div>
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
    answeredBy === undefined && !acceptedAsUserTurn(deliveries) && resendable(deleted)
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
