import type { Agent, MessageDeliveryMode } from "@legion/contracts";
import type {
  BroadcastExclusion,
  BroadcastRead,
  BroadcastRecipient,
} from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useParams } from "react-router-dom";
import { api } from "../../api/client";
import { readFailed, usePageRead } from "../../api/page-error";
import { broadcastQuery, whoAmIQuery } from "../../api/queries";
import { useReadBound } from "../../api/read-bound";
import { EmptyState } from "../../components/EmptyState";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { PageHeader } from "../../components/PageHeader";
import { LabelPill } from "../../components/Pill";
import { RETRYING } from "../../components/QueryError";
import { SectionError } from "../../components/SectionError";
import { useHoldUntilDrawn } from "../../components/useHoldUntilDrawn";
import { useNavigationState } from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  capabilitiesForTarget,
  capabilityLabel,
  deliveryMode,
  MODE_LABELS,
  retryGuidance,
} from "../conversation/delivery";
import {
  DeliveryRetry,
  DeliveryStatus,
  takenAsUserTurn,
} from "../conversation/TargetedMessageCard";
import { AgentName, type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { useKeyedWrite } from "../writes/useKeyedWrite";

import { deliveryAttempts } from "./attempts";
import { excludedParts } from "./broadcast-plan";
import { useMarkShownRepliesRead } from "./unread";

const CLAIM_LEASE_MS = 60_000;

export function answeredCount(recipients: readonly BroadcastRecipient[]): number {
  return recipients.filter((recipient) =>
    (recipient.replies ?? []).some((reply) => reply.author.kind === "session")
  ).length;
}

export function exclusionsFromState(state: unknown): readonly BroadcastExclusion[] {
  if (typeof state !== "object" || state === null) return [];
  const excluded = Reflect.get(state, "excluded");
  return Array.isArray(excluded) ? (excluded as BroadcastExclusion[]) : [];
}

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
  liveAgents: readonly Agent[] | undefined;
  recipient: BroadcastRecipient;
}): ReactNode {
  const text = useAgentText(recipient.session_id);
  const queryClient = useQueryClient();
  const [, holdThrough] = useReadBound(["broadcast", broadcastId]);
  const version = recipientVersion(recipient);
  const [drawing, holdUntilDrawn] = useHoldUntilDrawn(version);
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
        if (next === undefined || recipientVersion(next) !== version) holdUntilDrawn(press);
      });
      return holdThrough(read, press);
    },
    method: "POST",
    write: (mode, bounds) =>
      api.createCommentDelivery(
        recipient.message.id,
        `session:${recipient.session_id}`,
        mode,
        bounds
      ),
  });
  const retrying = retry.isPending || drawing;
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
  const taken = takenAsUserTurn(attempts);
  const stranded =
    latest?.state === "pending" && Date.now() - Date.parse(latest.createdAt) > CLAIM_LEASE_MS;
  return (
    <article aria-label={label} className={`rounded-lg border p-3 ${card} ${borderDefault}`}>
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
          retryable={answeredBy === undefined && !taken}
          targetName={recipientAgent}
        />
      )}
      {answeredBy !== undefined || taken || latest?.state === "sent" ? null : latest?.state ===
        "failed" ? (
        <DeliveryRetry
          capabilities={{ judged: capabilitiesForTarget(recipient.message.target, liveAgents) }}
          latest={latest}
          onRetry={retry.mutate}
          retrying={retrying}
          targetName={recipientAgent}
        />
      ) : latest === undefined || stranded ? (
        <div className="mt-3">
          <div className="flex">
            <Button
              onClick={(event) => {
                armHeldClick(event);
                retry.mutate(latest?.delivery ?? delivery);
              }}
              pending={retrying}
            >
              {retrying ? RETRYING : "Retry"}
            </Button>
          </div>
          <p className={`mt-1 text-xs ${textMutedOnCanvas}`}>
            {`Nobody is carrying this send. Retry uses ${MODE_LABELS[latest?.delivery ?? delivery]} again. ${retryGuidance}`}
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
              source={textSourceOf(
                "comment",
                reply.id,
                reply.issue_key,
                reply.question_document,
                reply.author.kind
              )}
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

export function BroadcastPage(): ReactNode {
  const { id = "" } = useParams<{ id: string }>();
  const toldToSender = exclusionsFromState(useNavigationState());
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const { agents, current } = useAgentRows();
  const broadcast = useQuery(broadcastQuery(id));
  const read = usePageRead(broadcastQuery(id).queryKey, broadcast);

  if (readFailed(broadcast)) {
    return (
      <SectionError
        message={`Could not load this broadcast: ${read.error instanceof Error ? read.error.message : "network error"}`}
        reads={[read]}
      />
    );
  }

  if (broadcast.data === undefined) return <LoadingSkeleton label="Loading broadcast" />;

  const sent = broadcast.data;
  const recipients = sent.recipients ?? [];
  const broadcastMode = deliveryMode(sent.delivery) ?? "steer";
  const sentByViewer = sent.author.kind === "user" && sent.author.id === viewer;
  const excluded = sentByViewer ? toldToSender : [];
  return (
    <section aria-label="Broadcast">
      <PageHeader
        back={{ to: "/agents/broadcasts", words: "All broadcasts" }}
        title={`Broadcast to ${recipients.length} ${recipients.length === 1 ? "agent" : "agents"}`}
      >
        <p className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
          <LabelPill>{capabilityLabel(sent.delivery)}</LabelPill>
          <AgentName actor={sent.author} inline />
          <Timestamp at={sent.created_at} />
          <span>
            {answeredCount(recipients)} of {recipients.length} answered
          </span>
        </p>
        {}
        <div className={`mt-2 ${textPrimaryOnCanvas}`}>
          <MarkdownBody
            localizeAgentTimestamps={sent.author.kind === "session"}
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
      </PageHeader>
      {recipients.length === 0 ? (
        <EmptyState label="Broadcast empty state" message="This broadcast reached no agent." />
      ) : (
        <div className="space-y-3">
          {recipients.map((recipient) => (
            <BroadcastRecipientRow
              broadcastId={id}
              delivery={broadcastMode}
              key={recipient.message.id}
              liveAgents={current ? agents : undefined}
              recipient={recipient}
            />
          ))}
        </div>
      )}
    </section>
  );
}
