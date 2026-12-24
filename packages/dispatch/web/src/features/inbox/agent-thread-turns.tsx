import type { ReactNode } from "react";

import type { MessageRead, MessageWithTrees } from "../../api/types";
import { linkHoverText, linkText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { deliveryAttempts, latestAttemptTo } from "../agents/attempts";
import { attemptOutcome, deliveryOutcome, shownReplies } from "../conversation/attempt-outcome";
import { DeliveryStatus } from "../conversation/DeliveryStatus";
import { targetPart } from "../conversation/delivery";
import { buildAgentLivePath } from "../refs/page-routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";

function LiveTurnNote({
  sessionId,
  withdrawn,
}: {
  sessionId: string;
  withdrawn: boolean;
}): ReactNode {
  return (
    <p className={`mt-1 flex flex-wrap items-center gap-x-1 text-xs ${textMutedOnSurfaceMuted}`}>
      {withdrawn ? (
        <span data-testid="agent-reply-withdrawn">A stop withdrew this message before it ran.</span>
      ) : (
        <span data-testid="agent-reply-accepted">Taken as a turn of the live conversation.</span>
      )}
      <WorkspaceLink
        className={`${linkText} ${linkHoverText}`}
        to={buildAgentLivePath({ left: sessionId, right: null })}
      >
        Live view
      </WorkspaceLink>
    </p>
  );
}

export interface AgentThreadTurn {
  readonly message: MessageWithTrees;
  readonly note: ReactNode;
}

export function agentThreadTurns(
  read: MessageRead,
  sessionId: string,
  liveAgents: readonly { readonly session_id: string }[] | undefined
): AgentThreadTurn[] {
  const conversation = [read.message, ...shownReplies(read)];
  const answeredParents = new Set<string | null>();
  for (const reply of conversation) {
    if (reply.author.kind === "session") answeredParents.add(reply.in_reply_to);
  }
  return conversation.map((message) => {
    const latest = latestAttemptTo(message, sessionId);
    const answered = answeredParents.has(message.id);
    const outcome = attemptOutcome(latest === undefined ? undefined : deliveryOutcome(latest));
    let note: ReactNode;
    if (outcome === "withdrawn") {
      note = <LiveTurnNote sessionId={sessionId} withdrawn />;
    } else if (answered || outcome === "answered") {
      note = undefined;
    } else if (outcome === "legacy-accepted" || outcome === "written") {
      note = <LiveTurnNote sessionId={sessionId} withdrawn={false} />;
    } else if (
      latest !== undefined &&
      (outcome === "pending" ||
        outcome === "not-yet-known" ||
        outcome === "taken" ||
        outcome === "unconfirmed" ||
        outcome === "refused")
    ) {
      const deliveries = message.deliveries ?? [];
      note = (
        <DeliveryStatus
          deliveries={deliveryAttempts(
            deliveries.slice(0, deliveries.indexOf(latest) + 1),
            targetPart(message.target),
            message.target,
            liveAgents
          )}
          targetName={{ sessionId, storedTitle: undefined }}
        />
      );
    }
    return { message, note };
  });
}
