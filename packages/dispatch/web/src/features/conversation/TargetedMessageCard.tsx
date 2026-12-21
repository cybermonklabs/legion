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

/** The current live capabilities behind a stored delivery target - a bare session, or a role
 *  re-resolved to whoever holds it now, since a role's holder can change between a recorded
 *  attempt and a retry rendered from it. `undefined` means unknown (no live registration),
 *  which every caller treats as permissive rather than as a reason to disable a control. So does
 *  an `agents` roster of `undefined`, which a caller passes while its read of the registry is
 *  not current (`useAgentStates`): a refilling or unreachable read says nothing about what a
 *  session takes. Every retry control must resolve through this from the delivery's own stored
 *  target - never from the attempt's recorded session, and never from an enclosing agent/session
 *  context, both of which can go stale after a role hands off. */
export function capabilitiesForTarget(
  target: string | null | undefined,
  agents: readonly Pick<AgentStateRow, "capabilities" | "roles" | "session_id">[] | undefined
): readonly string[] | undefined {
  if (target === null || target === undefined || agents === undefined) return undefined;
  // A session the roster names that advertises no capability takes none, so its empty list is
  // the answer; only a target the roster does not name leaves every capability unknown.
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

/** What a retry row judges its target's modes by: the capabilities its host judged
 *  (`capabilitiesForTarget`, `undefined` while unknown), or the delivery's stored target alone,
 *  which the row judges against the Conversation tab's roster (`useTabAgents`) as it draws. A
 *  card or a reply that read the roster itself would draw its text and every reply again at each
 *  change of it, and the tab's roster changes each time a newly drawn card brings a target whose
 *  row is not read yet. */
export type RetryCapabilities =
  | { readonly judged: readonly string[] | undefined }
  | { readonly tabTarget: string | null | undefined };

/** The retry row an unanswered targeted message keeps while its issue is open. A button is
 *  disabled only while the session does not take its mode. That reason renders as visible text
 *  beneath the button - not a `title` - so it reaches a phone, where a tooltip on a disabled
 *  control is unreachable. While a retry's write is out (`retrying`), every button of the row is
 *  held (`heldPress`), not disabled. The pressed one keeps the focus and its Tab stop, and a
 *  press of any of them sends nothing.
 *
 *  Retry re-sends in the attempt's OWN mode, and appears only while `isSafeRetry` holds for
 *  `latest`, the attempt the failure guidance above it describes: that send carries the same
 *  idempotency key, so if the message already landed the repeat is recognised and dropped - but
 *  only inside `DELIVERY_DUPLICATE_WINDOW_MS`, and only for an attempt that actually failed and
 *  that the session did not answer with an error. Offering it otherwise would be offering a
 *  second delivery, or no delivery, under a promise of one. The mode-change actions have no such
 *  limit: they are a different key and are honestly labelled "instead". */
export function DeliveryRetry({
  capabilities,
  latest,
  onRetry,
  retrying,
  targetName,
}: {
  capabilities: RetryCapabilities;
  /** The attempt this row retries; a message with none retries as a Send. */
  latest: TargetedMessageAttempt | undefined;
  onRetry: (delivery: MessageDeliveryMode) => void;
  retrying: boolean;
  targetName: AgentPart;
}): ReactNode {
  const tabAgents = useTabAgents();
  // Another mode cannot bypass the one accepted attempt per stored message. The normal
  // composer remains available for a new message.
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
  /** The session that answered the message, once one did; the card then reads "Answered by". */
  readonly answeredBy?: Actor;
  readonly body: ReactNode;
  readonly capabilities: RetryCapabilities;
  readonly current?: boolean;
  /** The message's deletion, where its author deleted it (`postDeletion`): a deleted message is
   *  sent again in no mode (`resendable`), so the card keeps no retry row, and it takes no reply
   *  (`409 POST_DELETED`), so the card offers no Reply. */
  readonly deleted: PostDeletion | null;
  readonly deliveries: readonly TargetedMessageAttempt[];
  readonly header: ReactNode;
  readonly onReply?: () => void;
  readonly onRetry?: (delivery: MessageDeliveryMode) => void;
  /** Holds the Reply button while the composer it would address is busy with a send. */
  readonly replyDisabled?: boolean;
  readonly register?: DwellRef;
  readonly retrying?: boolean;
  /** Who the message went to (`DeliveryStatus`). */
  readonly targetName: AgentPart;
  /** The replies beneath the message - the answer and every follow-up - as a nested list. */
  readonly thread?: ReactNode;
  readonly turnID: string;
}

/** Shared targeted-message presentation for issue turns and agent-card conversations. */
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
  // Narrowed once, so the render below needs no second test of the same condition.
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
