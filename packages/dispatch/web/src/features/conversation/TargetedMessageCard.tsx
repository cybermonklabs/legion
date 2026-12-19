import {
  DELETED_POST_DELIVERY_ERROR,
  type DeliveryAttemptState,
} from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { Actor, AgentStateRow, MessageDeliveryMode } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../../theme/classes";
import {
  secondaryButtonBorder,
  secondaryButtonText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { type AgentPart, AgentParts } from "../refs/AgentName";
import type { PostDeletion } from "../refs/post-marks";
import type { DwellRef } from "../shell/useDwell";
import {
  duplicateText,
  endedByDeleteText,
  failureGuidance,
  isSafeRetry,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  withGuidance,
} from "./delivery";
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

export interface TargetedMessageAttempt {
  /** The session took this attempt's message as its user's own turn and told Dispatch so: it
   *  answers in its own conversation, so no Dispatch reply is awaited. */
  readonly acceptedAs?: "user_turn" | null;
  readonly attempt: number;
  /** The session answered this attempt with an error (`DeliveryOutcome.answeredWithError`). */
  readonly answeredWithError?: boolean;
  readonly createdAt: string;
  readonly delivery: MessageDeliveryMode;
  /** The listener already held this message, so this attempt reached it and changed nothing. */
  readonly duplicate?: boolean;
  readonly error?: string | null;
  /** The listener kept this queued attempt for the role it was addressed to, for the role's next
   *  session, rather than storing it for a session (`keptForRole`). Absent means it did not. */
  readonly keptForRole?: boolean;
  readonly state: DeliveryAttemptState;
  /** The session this attempt reached (an agent part, so it is drawn by `AgentName`), else the
   *  address it was aimed at; a role address is text. */
  readonly targetName?: AgentPart;
  readonly withdrawnAt?: string | null;
}

/** Whether the session took a targeted message as its user's own turn: its latest attempt says
 *  so, as the session recorded it with Dispatch. Such a message has nothing to retry, and that
 *  outranks a `failed` the send recorded afterwards, since the session already said it took it. */
export function takenAsUserTurn(deliveries: readonly TargetedMessageAttempt[]): boolean {
  return deliveries.at(-1)?.acceptedAs === "user_turn";
}

/** What a failed attempt's line says: that the post's delete ended it, where it carries the
 *  delete's words - a delete ends a send, the send did not fail, as the Pinned tab's
 *  (`event-description.ts`) and the Activity tab's (`activity-model.ts`) lines say it - and why
 *  it failed otherwise. */
function failedText(attempt: Pick<TargetedMessageAttempt, "error">): string {
  return attempt.error === DELETED_POST_DELIVERY_ERROR
    ? endedByDeleteText
    : `Failed: ${attempt.error ?? "delivery failed"}`;
}

const WITHDRAWN = "A stop withdrew this message before it ran.";

/** The headline one targeted message gets: who answered it, that a stop withdrew it before it
 *  ran, that it reached the session's own conversation, that the post's delete ended it or why
 *  it failed, that it is queued for a session that is not running or kept for a role's next
 *  session, that it is still going out, that it is a BTW waiting on an answer, or that it was
 *  delivered, naming the mode as the composer does (`MODE_LABELS`). It is `AgentPart`s, so the
 *  agents it names keep their identity until `AgentParts` draws them.
 *  `asking` is that BTW branch, whose line ends in a separator because it carries a timestamp:
 *  the two belong to one decision, so the caller reads it here rather than restating the
 *  condition.
 *
 *  A BTW is tested before `duplicate`: an outstanding BTW is still waiting on its answer even
 *  when the send that carried it changed nothing, so the human must keep seeing that one is
 *  expected. */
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
    // Each sentence names a control in the retry row, so it is said only while that row is shown.
    const guidance = retryRow ? failureGuidance(delivery, "card") : undefined;
    return {
      parts: [guidance === undefined ? cause : withGuidance(cause, guidance)],
      asking: false,
    };
  }
  // A queued attempt is read before a pending one, a BTW's wait and a duplicate: the listener
  // took the message for a session that is not running, or kept it for a role's next session,
  // and that is the fact a person acts on, whatever mode it went in.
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

/** One earlier attempt's line: what it did, and the session it reached when it was made, which
 *  a later role hand-off does not change. An earlier attempt is never what Retry re-sends, so it
 *  never carries the safe-retry promise. */
function attemptSummary(attempt: TargetedMessageAttempt, targetName: AgentPart): AgentPart[] {
  if (attempt.withdrawnAt != null) return [WITHDRAWN];
  const reached = attempt.targetName ?? targetName;
  if (attempt.state === "failed") return [failedText(attempt)];
  if (attempt.state === "queued") return queuedAttemptParts(reached, attempt.keptForRole === true);
  if (attempt.duplicate === true) return [duplicateText];
  const verb = attempt.state === "pending" ? "Sending" : "Sent";
  return [`${verb} to `, reached, ` (${MODE_LABELS[attempt.delivery]})`];
}

/** What became of a targeted message: answered, withdrawn by a stop, taken into the session's
 *  conversation as the person's own turn, ended by the post's delete, failed, queued for a
 *  session that is not running or kept for a role's next session, asking (BTW), or sent - then
 *  the earlier attempts, oldest first. Shared by the card and by a delivered reply in its thread.
 *  `retryRow` is whether the surface shows `DeliveryRetry` beneath it, whose buttons the failure's
 *  guidance names. */
export function DeliveryStatus({
  answeredBy,
  deliveries,
  retryRow = false,
  targetName,
}: {
  /** The session that answered, once one did. */
  answeredBy?: Actor;
  deliveries: readonly TargetedMessageAttempt[];
  retryRow?: boolean;
  /** Who the message went to: the session its newest attempt reached, else its address. */
  targetName: AgentPart;
}): ReactNode {
  const delivery = deliveries.at(-1);
  const headline = deliveryHeadline(answeredBy, delivery, targetName, retryRow);
  return (
    <>
      <p className={`mt-2 text-sm font-semibold ${textPrimaryOnSurface}`}>
        <AgentParts parts={headline.parts} />
        {headline.asking ? <Timestamp at={delivery?.createdAt ?? ""} /> : null}
      </p>
      {deliveries.length > 1 ? (
        <div className={`mt-2 flex flex-col gap-1 text-xs ${textMutedOnSurface}`}>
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
