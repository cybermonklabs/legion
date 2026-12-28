import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { Actor, MessageDeliveryMode } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { textPrimaryOnSurface } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { type AgentPart, AgentParts } from "../refs/AgentName";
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
  readonly keptForRole?: boolean;
  readonly targetName?: AgentPart;
}

function failedText(attempt: Pick<TargetedMessageAttempt, "error">): string {
  return attempt.error === DELETED_POST_DELIVERY_ERROR
    ? endedByDeleteText
    : `Failed: ${attempt.error ?? "delivery failed"}`;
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
    const guidance = retryRow ? failureGuidance(delivery, "card") : undefined;
    return {
      parts: [guidance === undefined ? cause : withGuidance(cause, guidance)],
      asking: false,
    };
  }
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

function attemptSummary(attempt: TargetedMessageAttempt, targetName: AgentPart): AgentPart[] {
  const reached = attempt.targetName ?? targetName;
  const outcome = attemptOutcome(attempt);
  if (outcome !== "sent" && outcome !== "sending" && outcome !== "none")
    return deliveryHeadline(undefined, attempt, reached, false).parts;
  if (attempt.duplicate === true) return [duplicateText];
  const verb = outcome === "sending" ? "Sending" : "Sent";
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
