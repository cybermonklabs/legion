import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../../api/client";
import { broadcastQuery } from "../../api/queries";
import { useReadBound } from "../../api/read-bound";
import type {
  Agent,
  BroadcastExclusion,
  BroadcastRead,
  BroadcastRecipient,
  MessageDeliveryMode,
} from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { LabelPill } from "../../components/Pill";
import { useNavigationState } from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonBorder,
  secondaryButtonText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  capabilityLabel,
  deliveryMode,
  MODE_LABELS,
  strandedRetryGuidance,
} from "../conversation/delivery";
import {
  capabilitiesForTarget,
  DeliveryRetry,
  DeliveryStatus,
} from "../conversation/TargetedMessageCard";
import { useHoldUntilDrawn } from "../delivery/useHoldUntilDrawn";
import { AgentName, type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { useKeyedWrite } from "../writes/useKeyedWrite";

import { deliveryAttempts } from "./attempts";
import { excludedParts } from "./broadcast-plan";
import { useMarkShownRepliesRead } from "./unread";

/** How long the server leaves a delivery claim before another sender may take it
 *  (`model.DeliveryClaimFreeSQL`, one minute). Past it, a pending attempt is nobody's. */
const CLAIM_LEASE_MS = 60_000;

/** How many recipients have answered: a recipient whose thread carries a message the session
 *  itself wrote. The human's own follow-ups in that thread are not answers. */
export function answeredCount(recipients: readonly BroadcastRecipient[]): number {
  return recipients.filter((recipient) =>
    (recipient.replies ?? []).some((reply) => reply.author.kind === "session")
  ).length;
}

/** The sessions the send left out, handed over by the composer when it navigated here.
 *  Exclusions are not stored - they are a fact about one send, not about the broadcast - so
 *  this is the only place they can be shown, and only to the human who sent it. */
export function exclusionsFromState(state: unknown): readonly BroadcastExclusion[] {
  if (typeof state !== "object" || state === null) return [];
  const excluded = Reflect.get(state, "excluded");
  return Array.isArray(excluded) ? (excluded as BroadcastExclusion[]) : [];
}

/** What the retry controls depend on: the latest delivery and whether the agent answered. */
function recipientVersion(recipient: BroadcastRecipient): string {
  const latest = recipient.message.deliveries?.at(-1);
  const answered = recipient.replies?.some((reply) => reply.author.kind === "session") ?? false;
  return `${latest?.attempt}:${latest?.state}:${latest?.created_at}:${answered}`;
}

function BroadcastRecipientRow({
  broadcastId,
  delivery,
  liveAgents,
  recipient,
}: {
  broadcastId: string;
  delivery: MessageDeliveryMode;
  /** `undefined` while the agent list's read is not current: every capability is then unknown
   *  (`capabilitiesForTarget`), never "not supported". */
  liveAgents: readonly Agent[] | undefined;
  recipient: BroadcastRecipient;
}): ReactNode {
  const text = useAgentText(recipient.session_id);
  const queryClient = useQueryClient();
  const [, holdThrough] = useReadBound(["broadcast", broadcastId]);
  const version = recipientVersion(recipient);
  const [drawing, holdUntilDrawn] = useHoldUntilDrawn(version);
  // The recipient is the session the broadcast addressed: `AgentName` draws it wherever the row
  // names it, and the row's accessible name is the same name as text.
  const recipientAgent: AgentPart = { sessionId: recipient.session_id, storedTitle: undefined };
  const label = text.sessionText(recipient.session_id, undefined);
  const retry = useKeyedWrite({
    label: (mode: MessageDeliveryMode) => `Delivery to ${label} again, as ${MODE_LABELS[mode]}`,
    onMutate: pressOfWrite,
    onSuccess: (_attempt, _mode, press: WritePress) => {
      const read = queryClient.invalidateQueries({ queryKey: ["broadcast"] }).then(() => {
        const refreshed = queryClient.getQueryData<BroadcastRead>(["broadcast", broadcastId]);
        if (refreshed === undefined) return;
        const next = refreshed.recipients?.find((row) => row.session_id === recipient.session_id);
        // Keep the press live only for a changed read. A failed or unchanged read does not
        // leave a draw hold on the retry controls.
        if (next === undefined || recipientVersion(next) !== version) holdUntilDrawn(press);
      });
      return holdThrough(read, press);
    },
    method: "POST",
    write: (mode, bounds) => api.createMessageDelivery(recipient.message.id, mode, bounds),
  });
  const retrying = retry.isPending || drawing;
  // The row shows the recipient's whole thread, so its replies are read. Only these: the
  // session's replies anywhere else, older or newer, stay unread until a view shows them.
  const replies = recipient.replies ?? [];
  useMarkShownRepliesRead(recipient.session_id, replies);
  const answer = replies.find((reply) => reply.author.kind === "session");
  const answeredBy = answer?.author;
  const attempts = deliveryAttempts(
    recipient.message.deliveries ?? [],
    recipientAgent,
    recipient.message.target
  );
  const latest = attempts.at(-1);
  // A pending attempt nobody has come back to. The server frees a claim after a minute
  // (`model.DeliveryClaimFreeSQL`), and it judges the claim; this reads the attempt's own
  // timestamp, which is never later than the claim, so at worst the retry is offered a moment
  // early - and a same-mode retry of a send that landed is recognised as a repeat and dropped
  // (`DELIVERY_DUPLICATE_WINDOW_MS` in `@legion/contracts`), so early is safe.
  const stranded =
    latest?.state === "pending" && Date.now() - Date.parse(latest.createdAt) > CLAIM_LEASE_MS;
  const capabilities = capabilitiesForTarget(recipient.message.target, liveAgents);
  return (
    <article aria-label={label} className={`rounded-xl border p-3 ${card} ${borderDefault}`}>
      <h3 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>
        <AgentName
          className="break-words"
          sessionId={recipient.session_id}
          storedTitle={undefined}
        />
      </h3>
      {latest === undefined ? (
        <p className={`mt-2 text-sm font-semibold ${dangerText}`}>
          <AgentParts
            parts={["Not sent to ", recipientAgent, ": no delivery attempt was recorded."]}
          />
        </p>
      ) : (
        <DeliveryStatus
          answeredBy={answeredBy}
          deliveries={attempts}
          retryRow={answeredBy === undefined && latest.state === "failed"}
          targetName={recipientAgent}
        />
      )}
      {answeredBy !== undefined || latest?.state === "sent" ? null : latest?.state === "failed" ? (
        // A failure is settled news: the same-mode retry, which `DeliveryRetry` offers on the
        // attempt's own `isSafeRetry`, and, since nothing is outstanding, the mode-change sends too.
        <DeliveryRetry
          canAside={capabilities?.includes("aside") !== false}
          canBtw={capabilities?.includes("btw") !== false}
          canSteer={capabilities?.includes("steer") !== false}
          latest={latest}
          onRetry={retry.mutate}
          retrying={retrying}
          targetName={recipientAgent}
        />
      ) : latest === undefined || stranded ? (
        // Outstanding, and nobody is carrying it. Only the attempt's own mode is offered: the
        // frame may already have reached the agent, and a repeat of the same mode is recognised
        // by its dedupe key while a different mode is a new key - that would be a second delivery.
        // While the retry is out, Retry is held (`heldPress`), not disabled: it keeps the focus
        // and its Tab stop, and a press of it sends nothing.
        <div className="mt-3">
          <button
            className={`min-h-11 rounded-lg border px-3 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText}`}
            {...heldPress(retrying, () => retry.mutate(latest?.delivery ?? delivery))}
            type="button"
          >
            Retry
          </button>
          <p className={`mt-1 text-xs ${textMutedOnCanvas}`}>
            {strandedRetryGuidance(latest?.delivery ?? delivery, latest?.createdAt)}
          </p>
        </div>
      ) : null}
      {replies.map((reply) => (
        <div className={`mt-2 border-t pt-2 ${borderDefault}`} key={reply.id}>
          <p className={`flex items-baseline gap-2 text-xs ${textSecondaryOnCanvas}`}>
            <AgentName actor={reply.author} className="font-semibold" inline />
            <Timestamp at={reply.created_at} />
          </p>
          <div className={textPrimaryOnCanvas}>
            <MarkdownBody
              taskComments={WHOLE_TEXT}
              markdown={reply.body}
              source={textSourceOf("message", reply.id, reply.issue_key, reply.question_document)}
              surface="broadcast-recipient-reply"
              tree={reply.body_tree}
              wholeText
            />
          </div>
        </div>
      ))}
    </article>
  );
}

/** One broadcast: what was sent, and where every recipient's copy of it got to. */
export function BroadcastPage(): ReactNode {
  const { id = "" } = useParams<{ id: string }>();
  const excluded = exclusionsFromState(useNavigationState());
  const { agents, current } = useAgentRows();
  const broadcast = useQuery(broadcastQuery(id));

  if (broadcast.isPending) return <LoadingSkeleton label="Loading broadcast" />;
  if (broadcast.isError) {
    return (
      <p className={dangerText}>
        Could not load this broadcast:{" "}
        {broadcast.error instanceof Error ? broadcast.error.message : "network error"}
      </p>
    );
  }

  const sent = broadcast.data;
  const recipients = sent.recipients ?? [];
  // The mode the broadcast went in, narrowed for the Retry a row offers when no attempt of its
  // own recorded one: a word this build knows no mode for retries as Send, which is what an
  // attempt carrying such a word already retries as (`deliveryAttempts`).
  const broadcastMode = deliveryMode(sent.delivery) ?? "steer";
  return (
    <section aria-label="Broadcast">
      <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to="/agents/broadcasts">
          ← All broadcasts
        </Link>
        <h1 className={`mt-1 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Broadcast to {recipients.length} {recipients.length === 1 ? "agent" : "agents"}
        </h1>
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <LabelPill>{capabilityLabel(sent.delivery)}</LabelPill>
          <AgentName actor={sent.author} inline />
          <Timestamp at={sent.created_at} />
          <span>
            {answeredCount(recipients)} of {recipients.length} answered
          </span>
        </p>
        {/* No `source`: why a broadcast's own body is no record is the reading list's
            `broadcast-sent-body` (`DISPATCH_READING_SURFACES`). */}
        <div className={`mt-2 ${textPrimaryOnCanvas}`}>
          <MarkdownBody
            markdown={sent.body}
            surface="broadcast-sent-body"
            taskComments={WHOLE_TEXT}
            tree={sent.body_tree}
            wholeText
          />
        </div>
        {excluded.length === 0 ? null : (
          <p className={`mt-2 text-sm ${dangerText}`}>
            <AgentParts
              parts={excludedParts(
                excluded.map((item) => ({
                  reason: item.reason,
                  sessionId: item.session_id,
                  storedTitle: item.title,
                }))
              )}
            />
            . Nothing was sent to them.
          </p>
        )}
      </header>
      {recipients.length === 0 ? (
        <EmptyState label="Broadcast empty state" message="This broadcast reached no agent." />
      ) : (
        <div className="space-y-3">
          {recipients.map((recipient) => (
            <BroadcastRecipientRow
              broadcastId={id}
              delivery={broadcastMode}
              key={recipient.session_id}
              liveAgents={current ? agents : undefined}
              recipient={recipient}
            />
          ))}
        </div>
      )}
    </section>
  );
}
