import type { Actor, MessageDeliveryMode } from "@legion/contracts";
import {
  DELIVERY_CAPABILITIES,
  type DeliveryAttemptState,
} from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import { type ReactNode, useId, useState } from "react";
import { armHeldClick, refusedFor } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { RETRYING } from "../../components/QueryError";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../../theme/classes";
import { secondaryButtonBorder, textMutedOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts, Avatar, useAgentText } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import { capabilitiesForTarget, MODE_LABELS, resendable } from "./delivery";
import { attemptParts, deliveryHeadline, type TargetedMessageAttempt } from "./delivery-headline";
import { ReplyButton } from "./ReplyButton";
import { useTabAgents } from "./tab-values";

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
              Attempt {attempt.attempt}:{" "}
              <AgentParts parts={attemptParts(attempt, attempt.targetName ?? targetName)} />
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

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
function otherModeSending(mode: MessageDeliveryMode, again: boolean): string {
  if (!again) return `Sending as ${MODE_LABELS[mode]}…`;
  return mode === "steer" ? "Sending again…" : `Sending again as ${MODE_LABELS[mode]}…`;
}

=======
function resendLabel(mode: MessageDeliveryMode, used: MessageDeliveryMode, again: boolean): string {
  if (!again) return `Use ${MODE_LABELS[mode]} instead`;
  return mode === used ? "Send again" : `Send again as ${MODE_LABELS[mode]}`;
}

function resendRefusal(
  capabilities: readonly string[] | undefined,
  mode: MessageDeliveryMode
): string | undefined {
  if (takesMode(capabilities, mode)) return undefined;
  const other =
    mode === "steer" && takesMode(capabilities, "btw") ? ` — use ${MODE_LABELS.btw}.` : ".";
  return `does not support ${MODE_LABELS[mode]}${other}`;
}

const MODE_BUTTON_BOX = {
  link: "flex min-h-8 any-pointer-coarse:min-h-11",
  secondary: "flex items-center max-xl:any-pointer-coarse:min-h-11",
} as const;

>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
function DeliveryModeRetry({
  children,
  description,
  onRetry,
  refusal,
  retrying,
  targetName,
  variant,
}: {
  readonly children: string;
  readonly description?: string | undefined;
  readonly onRetry: () => void;
  readonly refusal: string | undefined;
  readonly retrying: boolean;
  readonly targetName: AgentPart;
  readonly variant: keyof typeof MODE_BUTTON_BOX;
}): ReactNode {
  const agentText = useAgentText(targetName);
  const reasonId = useId();
  const reason =
    refusal === undefined
      ? undefined
      : { id: reasonId, words: `${agentText.part(targetName)} ${refusal}` };
  return (
    <div>
      <div className={MODE_BUTTON_BOX[variant]}>
        <Button
          aria-description={description}
          onClick={(event) => {
            armHeldClick(event);
            onRetry();
          }}
          pending={retrying}
          {...refusedFor(reason)}
          variant={variant}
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
  variant: keyof typeof MODE_BUTTON_BOX;
  withdrawn: boolean;
}): ReactNode {
  const again = state === "sent" && !withdrawn;
  const others = DELIVERY_CAPABILITIES.filter((mode) => mode !== used);
  return (again ? [used, ...others] : others).map((mode) => (
    <DeliveryModeRetry
      description={again ? "The agent may see this again." : undefined}
      key={mode}
      onRetry={() => onRetry(mode)}
      refusal={resendRefusal(capabilities, mode)}
      retrying={retrying}
      targetName={targetName}
      variant={variant}
    >
      {resendLabel(mode, used, again)}
    </DeliveryModeRetry>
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
  const [pressed, setPressed] = useState<MessageDeliveryMode>();
  const retry = (delivery: MessageDeliveryMode) => {
    setPressed(delivery);
    onRetry(delivery);
  };
  const sending = retrying ? pressed : undefined;
  const taken =
    "judged" in capabilities
      ? capabilities.judged
      : capabilitiesForTarget(capabilities.tabTarget, tabAgents);
  const mode = latest?.delivery ?? "steer";
  const withdrawn = latest?.withdrawnAt != null;
  return (
    <div className="mt-3 flex flex-wrap gap-3 xl:any-pointer-coarse:gap-y-4">
      {latest?.state !== "failed" && !withdrawn ? null : (
        <DeliveryModeRetry
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
          onRetry={() => retry(mode)}
          refusal={supports[mode] ? undefined : `does not support ${MODE_LABELS[mode]}.`}
=======
          onRetry={() => onRetry(mode)}
          refusal={takesMode(taken, mode) ? undefined : `does not support ${MODE_LABELS[mode]}.`}
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
          retrying={retrying}
          targetName={targetName}
          variant="secondary"
        >
          {sending === mode ? RETRYING : "Retry"}
        </DeliveryModeRetry>
      )}
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
      {mode === "btw" ? null : (
        <DeliveryModeRetry
          description={otherModeDescription}
          onRetry={() => retry("btw")}
          refusal={supports.btw ? undefined : `does not support ${MODE_LABELS.btw}.`}
          retrying={retrying}
          targetName={targetName}
        >
          {sending === "btw" ? otherModeSending("btw", again) : otherModeLabel("btw", again)}
        </DeliveryModeRetry>
      )}
      {mode === "steer" ? null : (
        <DeliveryModeRetry
          description={otherModeDescription}
          onRetry={() => retry("steer")}
          refusal={
            supports.steer
              ? undefined
              : `does not support ${MODE_LABELS.steer}${supports.btw ? ` — use ${MODE_LABELS.btw}.` : "."}`
          }
          retrying={retrying}
          targetName={targetName}
        >
          {sending === "steer" ? otherModeSending("steer", again) : otherModeLabel("steer", again)}
        </DeliveryModeRetry>
      )}
=======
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
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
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
