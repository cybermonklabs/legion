import { Button } from "@legion/design/components/Button";
import { EmptyState } from "@legion/design/components/EmptyState";
import { LabelPill } from "@legion/design/components/Pill";
import { Row, RowGrid, RowMetadata, RowState } from "@legion/design/components/Row";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../../api/client";
import { broadcastQuery } from "../../api/queries";
import type {
  Agent,
  BroadcastExclusion,
  BroadcastRecipient,
  MessageDeliveryMode,
} from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { useNavigationState } from "../../lib/page-address";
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
} from "../conversation/TargetedMessageDelivery";
import { useAgents } from "../conversation/useAgents";
import { AgentName, type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { Timestamp } from "../refs/Timestamp";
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

function BroadcastRecipientRow({
  delivery,
  liveAgents,
  recipient,
}: {
  delivery: MessageDeliveryMode;
  /** `undefined` while the agent list's read is not current: every capability is then unknown
   *  (`capabilitiesForTarget`), never "not supported". */
  liveAgents: readonly Agent[] | undefined;
  recipient: BroadcastRecipient;
}): ReactNode {
  const text = useAgentText();
  const queryClient = useQueryClient();
  // The recipient is the session the broadcast addressed: `AgentName` draws it wherever the row
  // names it, and the row's accessible name is the same name as text.
  const recipientAgent: AgentPart = { sessionId: recipient.session_id, storedTitle: undefined };
  const label = text.sessionText(recipient.session_id, undefined);
  const retry = useKeyedWrite({
    label: (mode: MessageDeliveryMode) => `Delivery to ${label} again, as ${MODE_LABELS[mode]}`,
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ["broadcast"] }),
    method: "POST",
    write: (mode, bounds) => api.createMessageDelivery(recipient.message.id, mode, bounds),
  });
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
    <article aria-label={label} className={`rounded-card border p-3 ${card} ${borderDefault}`}>
      <Row>
        <RowGrid>
          <RowMetadata>
            <h3 className={`type-body font-semibold ${textPrimaryOnCanvas}`}>
              <AgentName
                className="break-words"
                sessionId={recipient.session_id}
                storedTitle={undefined}
              />
            </h3>
          </RowMetadata>
        </RowGrid>
        {latest === undefined ? (
          <p className={`mt-2 type-body font-semibold ${dangerText}`}>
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
        {answeredBy !== undefined || latest?.state === "sent" ? null : latest?.state ===
          "failed" ? (
          // A failure is settled news: the same-mode retry, which `DeliveryRetry` offers on the
          // attempt's own `isSafeRetry`, and, since nothing is outstanding, the mode-change sends too.
          <DeliveryRetry
            canAside={capabilities?.includes("aside") !== false}
            canBtw={capabilities?.includes("btw") !== false}
            canSteer={capabilities?.includes("steer") !== false}
            latest={latest}
            onRetry={retry.mutate}
            retrying={retry.isPending}
            targetName={recipientAgent}
          />
        ) : latest === undefined || stranded ? (
          // Outstanding, and nobody is carrying it. Only the attempt's own mode is offered: the
          // frame may already have reached the agent, and a repeat of the same mode is recognised
          // by its dedupe key while a different mode is a new key - that would be a second delivery.
          <div className="mt-3">
            <Button
              held={retry.isPending}
              onPress={() => retry.mutate(latest?.delivery ?? delivery)}
              type="button"
              variant="secondary"
            >
              Retry
            </Button>
            <p className={`mt-1 type-meta ${textMutedOnCanvas}`}>
              {strandedRetryGuidance(latest?.delivery ?? delivery, latest?.createdAt)}
            </p>
          </div>
        ) : null}
      </Row>
      {replies.map((reply) => (
        <div className={`mt-2 border-t pt-2 ${borderDefault}`} key={reply.id}>
          <Row>
            <RowGrid>
              <RowMetadata className={`type-meta ${textSecondaryOnCanvas}`}>
                <AgentName actor={reply.author} className="font-semibold" inline />
                <Timestamp at={reply.created_at} ownStop />
              </RowMetadata>
            </RowGrid>
          </Row>
          <div className={textPrimaryOnCanvas}>
            <MarkdownBody
              markdown={reply.body}
              source={textSourceOf("message", reply.id, reply.issue_key)}
              surface="broadcast-recipient-reply"
              tree={reply.body_tree}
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
  const { agents, current } = useAgents(true, true);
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
      <header className={`mb-6 border-b pb-4 ${borderDefault}`}>
        <Link className={`type-body ${linkText} ${linkHoverText}`} to="/agents/broadcasts">
          ← All broadcasts
        </Link>
        <h1 className={`mt-1 type-title font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
          Broadcast to {recipients.length} {recipients.length === 1 ? "agent" : "agents"}
        </h1>
        <Row className="mt-1">
          <RowGrid>
            <RowMetadata className={`type-body ${textMutedOnCanvas}`}>
              <LabelPill>{capabilityLabel(sent.delivery)}</LabelPill>
              <span>
                <AgentName actor={sent.author} inline />
              </span>
              <Timestamp at={sent.created_at} ownStop />
            </RowMetadata>
            <RowState>
              <span className={`type-body ${textMutedOnCanvas}`}>
                {answeredCount(recipients)} of {recipients.length} answered
              </span>
            </RowState>
          </RowGrid>
        </Row>
        {/* No `source`: why a broadcast's own body is no record is the reading list's
            `broadcast-sent-body` (`DISPATCH_READING_SURFACES`). */}
        <div className={`mt-2 ${textPrimaryOnCanvas}`}>
          <MarkdownBody markdown={sent.body} surface="broadcast-sent-body" tree={sent.body_tree} />
        </div>
        {excluded.length === 0 ? null : (
          <p className={`mt-2 type-body ${dangerText}`}>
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
