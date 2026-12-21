import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { Actor, MessageDeliveryMode } from "../../api/types";
import { textPrimaryOnSurface } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts } from "../refs/AgentName";
import { Timestamp } from "../refs/Timestamp";
import { attemptLines, attemptOutcome, failureGuidance } from "./attempt-outcome";
import {
  type DeliveryOutcome,
  duplicateText,
  endedByDeleteText,
  MODE_LABELS,
  queuedAttemptParts,
  withGuidance,
} from "./delivery";

export interface TargetedMessageAttempt extends DeliveryOutcome {
  readonly attempt: number;
  readonly delivery: MessageDeliveryMode;
  readonly error?: string | null;
  /** The listener kept this queued attempt for the role it was addressed to, for the role's next
   *  session, rather than storing it for a session (`keptForRole`). Absent means it did not. */
  readonly keptForRole?: boolean;
  /** The session this attempt reached (an agent part, so it is drawn by `AgentName`), else the
   *  address it was aimed at; a role address is text. */
  readonly targetName?: AgentPart;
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
  const outcome = attemptOutcome(delivery);
  if (outcome === "withdrawn") return { parts: [WITHDRAWN], asking: false };
  if (outcome === "answered") return { parts: ["Answered"], asking: false };
  if ((outcome === "legacy-accepted" || outcome === "written") && delivery !== undefined) {
    return {
      parts: ["Delivered to ", targetName, `'s conversation (${MODE_LABELS[delivery.delivery]})`],
      asking: false,
    };
  }
  const [notice] = attemptLines(outcome, delivery);
  if (notice !== undefined) return { parts: [notice], asking: false };
  if (outcome === "refused" && delivery !== undefined) {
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
  if (outcome === "queued") {
    return {
      parts: queuedAttemptParts(targetName, delivery?.keptForRole === true),
      asking: false,
    };
  }
  const mode = delivery?.delivery ?? "steer";
  if (outcome === "sending")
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
  const reached = attempt.targetName ?? targetName;
  const outcome = attemptOutcome(attempt);
  if (outcome !== "sent" && outcome !== "sending" && outcome !== "none")
    return deliveryHeadline(undefined, attempt, reached, false).parts;
  if (attempt.duplicate === true) return [duplicateText];
  const verb = outcome === "sending" ? "Sending" : "Sent";
  return [`${verb} to `, reached, ` (${MODE_LABELS[attempt.delivery]})`];
}

/** What became of a targeted message: answered, withdrawn by a stop, taken into the session's
 *  conversation as the person's own turn, ended by the post's delete, failed, queued for a
 *  session that is not running or kept for a role's next session, asking (BTW), or sent - then
 *  the earlier attempts, oldest first. Shared by the card, by a delivered reply in its thread and
 *  by the Inbox's agent thread (`inbox/agent-thread-turns.tsx`): so it is a module of its own,
 *  and the card's retry row and the Conversation tab's roster stay out of that thread's chunk.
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
  // The lines after the headline's own (`attemptLines`), such as a not-yet-known reply's words or a
  // held line, which a session's answer leaves out.
  const details =
    answeredBy === undefined ? attemptLines(attemptOutcome(delivery), delivery).slice(1) : [];
  return (
    <>
      <p className={`mt-2 text-sm font-semibold ${textPrimaryOnSurface}`}>
        <AgentParts parts={headline.parts} />
        {headline.asking ? <Timestamp at={delivery?.createdAt ?? ""} /> : null}
      </p>
      {details.map((line) => (
        <p className={`mt-2 text-sm ${textMutedOnSurface}`} key={line}>
          {line}
        </p>
      ))}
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
