import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { api } from "../../api/client";
import { agentMessagesQuery, userAgentStateQuery } from "../../api/queries";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { Agent, MessageDeliveryMode, MessageRead, MessageWithTrees } from "../../api/types";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MODE_LABELS } from "../conversation/delivery";
import { ReplyTurn, ThreadReplies } from "../conversation/ReplyTurn";
import {
  capabilitiesForTarget,
  RoleTarget,
  TargetedMessageCard,
} from "../conversation/TargetedMessageCard";
import { AgentName, type AgentPart, useAgentText } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { QuotableText } from "../threads/SelectedWordsBar";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import type { AgentReply } from "./AgentMessageComposer";
import { deliveryAttempts, replyRetry } from "./attempts";
import { agentReplyTo } from "./exchange-delivery";
import { storeAgentState, useMarkRepliesRead, useUnreadAtOpen } from "./unread";

function rowTarget(agent: Agent): AgentPart {
  return { sessionId: agent.session_id, storedTitle: agent.title };
}

type AgentQuoteReply = (reply: AgentReply, blocks: readonly string[]) => void;

interface AgentExchangeProps {
  agent: Agent;
  holdThroughRead: (press: WritePress) => Promise<void>;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  read: MessageRead;
  replyDisabled: boolean;
}

function useAgentDeliveryRetry(
  agent: Agent,
  messageId: string,
  holdThroughRead: AgentExchangeProps["holdThroughRead"]
) {
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  return useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${label} again, as ${MODE_LABELS[delivery]}`,
    onMutate: pressOfWrite,
    onSuccess: (_attempt, _delivery, press: WritePress) => holdThroughRead(press),
    method: "POST",
    write: (delivery, bounds) => api.createMessageDelivery(messageId, delivery, bounds),
  });
}

function AgentExchangeReply({
  agent,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  reply,
  replyDisabled,
}: AgentExchangeProps & { reply: MessageWithTrees }): ReactNode {
  const retry = useAgentDeliveryRetry(agent, reply.id, holdThroughRead);
  const replies = read.replies ?? [];
  const parent = [read.message, ...replies].find((item) => item.id === reply.in_reply_to);
  const answer = replies.find(
    (candidate) => candidate.in_reply_to === reply.id && candidate.author.kind === "session"
  );
  const capabilities = capabilitiesForTarget(read.message.target, liveAgents);
  return (
    <ReplyTurn
      at={reply.created_at}
      author={reply.author}
      delivery={
        (reply.deliveries ?? []).length === 0
          ? undefined
          : {
              answeredBy: answer?.author,
              attempts: deliveryAttempts(reply.deliveries ?? [], rowTarget(agent), reply.target),
              retry: replyRetry({ judged: capabilities }, retry),
              targetName: rowTarget(agent),
            }
      }
      deleted={postDeletion(reply)}
      edited={reply.edited_at}
      onReply={() => onReply(agentReplyTo(agent, read, reply))}
      quote={
        parent === undefined
          ? undefined
          : {
              author: parent.author,
              block: reply.reply_block,
              deleted: postDeletion(parent),
              edited: parent.edited_at,
              excerpt: parent.body,
              excerptTree: parent.body_tree,
              source: textSourceOf(
                "message",
                parent.id,
                parent.issue_key,
                parent.question_document
              ),
              ...(parent.issue_key === null
                ? {}
                : {
                    to: buildIssuePath({ id: parent.id, key: parent.issue_key, kind: "message" }),
                  }),
            }
      }
      replyDisabled={replyDisabled}
      turnID={`message:${reply.id}`}
    >
      <QuotableText
        onQuote={
          onQuoteReply === undefined || postDeletion(reply) !== null
            ? undefined
            : (blocks) => onQuoteReply(agentReplyTo(agent, read, reply), blocks)
        }
      >
        <div className={textPrimaryOnCanvas}>
          <PostBody
            taskComments={WHOLE_TEXT}
            deleted={postDeletion(reply)}
            markdown={reply.body}
            source={textSourceOf("message", reply.id, reply.issue_key, reply.question_document)}
            surface="agents-row-reply"
            tree={reply.body_tree}
            wholeText
          />
        </div>
      </QuotableText>
    </ReplyTurn>
  );
}

function AgentTargetedMessage({
  agent,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  replyDisabled,
}: AgentExchangeProps): ReactNode {
  const retry = useAgentDeliveryRetry(agent, read.message.id, holdThroughRead);
  const replies = read.replies ?? [];
  const answer = replies.find((reply) => reply.author.kind === "session");
  return (
    <TargetedMessageCard
      answeredBy={answer?.author}
      body={
        <>
          <p className={`flex flex-wrap items-baseline gap-x-2 text-sm ${textSecondaryOnCanvas}`}>
            <AgentName actor={read.message.author} className="font-semibold" inline />
            <RoleTarget target={read.message.target} />
            <span>
              <Timestamp at={read.message.created_at} />
              <EditedMark at={read.message.edited_at} deleted={postDeletion(read.message)} />
            </span>
          </p>
          <QuotableText
            onQuote={
              onQuoteReply === undefined || postDeletion(read.message) !== null
                ? undefined
                : (blocks) => onQuoteReply(agentReplyTo(agent, read, read.message), blocks)
            }
          >
            <div className={textPrimaryOnCanvas}>
              <PostBody
                taskComments={WHOLE_TEXT}
                deleted={postDeletion(read.message)}
                markdown={read.message.body}
                source={textSourceOf(
                  "message",
                  read.message.id,
                  read.message.issue_key,
                  read.message.question_document
                )}
                surface="agents-row-message"
                tree={read.message.body_tree}
                wholeText
              />
            </div>
          </QuotableText>
        </>
      }
      capabilities={{ judged: capabilitiesForTarget(read.message.target, liveAgents) }}
      deleted={postDeletion(read.message)}
      deliveries={deliveryAttempts(
        read.message.deliveries ?? [],
        rowTarget(agent),
        read.message.target
      )}
      header={null}
      onReply={() => onReply(agentReplyTo(agent, read, read.message))}
      onRetry={retry.mutate}
      replyDisabled={replyDisabled}
      retrying={retry.isPending}
      targetName={rowTarget(agent)}
      thread={
        replies.length === 0 ? null : (
          <ThreadReplies>
            {replies.map((reply) => (
              <AgentExchangeReply
                agent={agent}
                holdThroughRead={holdThroughRead}
                key={reply.id}
                liveAgents={liveAgents}
                onQuoteReply={onQuoteReply}
                onReply={onReply}
                read={read}
                reply={reply}
                replyDisabled={replyDisabled}
              />
            ))}
          </ThreadReplies>
        )
      }
      turnID={`message:${read.message.id}`}
    />
  );
}

function exchangeActivityAt(read: MessageRead): string {
  return ((read.replies ?? []).at(-1) ?? read.message).created_at;
}

function exchangesAfter(
  exchanges: readonly MessageRead[],
  clearedBefore: string | undefined
): readonly MessageRead[] {
  if (clearedBefore === undefined) return exchanges;
  return exchanges.filter((read) => compareTimestamps(exchangeActivityAt(read), clearedBefore) > 0);
}

const CONVERSATION_NOT_LOADED = "Could not load this conversation.";

export function AgentMessageList({
  agent,
  liveAgents,
  onQuoteReply,
  onReply,
  open,
  replyDisabled,
}: {
  agent: Agent;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  open: boolean;
  replyDisabled: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const messages = useQuery(agentMessagesQuery(agent.session_id));
  const agentState = useQuery(userAgentStateQuery());
  const [showOlder, setShowOlder] = useState(false);
  const [showCleared, setShowCleared] = useState(false);
  const messagesKey = agentMessagesQuery(agent.session_id).queryKey;
  const [unsettled, holdThrough] = useReadBound(messagesKey);
  const holdThroughRead = (press: WritePress) =>
    holdThrough(invalidateWaitingForPaused(queryClient, messagesKey), press);
  const clearedBefore = agentState.data?.[agent.session_id]?.cleared_before;
  const all = messages.data ?? [];
  const unread = exchangesAfter(all, clearedBefore);
  const visible = showCleared ? all : unread;
  const [newest, ...older] = visible;
  const unreadAtOpen = useUnreadAtOpen(messages.data, open);
  const olderShown = older.filter((read) => unreadAtOpen?.has(read.message.id) === true);
  const olderFolded = older.filter((read) => !olderShown.includes(read));
  const rendered =
    newest === undefined ? [] : [newest, ...olderShown, ...(showOlder ? olderFolded : [])];
  useMarkRepliesRead(
    agent.session_id,
    !open || messages.isPending || agentState.isPending ? undefined : rendered
  );
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  const clear = useKeyedWrite({
    method: "PUT",
    write: (cutoff: string, bounds) =>
      api.putAgentState(agent.session_id, { cleared_before: cutoff }, bounds),
    label: () => `Conversation with ${label} cleared`,
    onSuccess: (next) => {
      setShowCleared(false);
      if (next !== null) storeAgentState(queryClient, agent.session_id, next);
    },
  });
  if (messages.isPending || agentState.isPending) return null;
  if (messages.isError || agentState.isError) {
    return <p className={`mt-3 text-sm ${dangerText}`}>{CONVERSATION_NOT_LOADED}</p>;
  }
  if (all.length === 0) return null;
  const row = (read: MessageRead) => (
    <AgentTargetedMessage
      agent={agent}
      holdThroughRead={holdThroughRead}
      key={read.message.id}
      liveAgents={liveAgents}
      onQuoteReply={onQuoteReply}
      onReply={onReply}
      read={read}
      replyDisabled={replyDisabled}
    />
  );
  return (
    <div className={`mt-3 border-t pt-3 ${borderDefault}`}>
      {unsettled === undefined ? null : (
        <p className={`mt-3 text-sm ${dangerText}`}>
          {CONVERSATION_NOT_LOADED} {unsettled}.
        </p>
      )}
      {newest === undefined ? null : (
        <ol aria-label={`Conversation with ${label}`} className="space-y-2">
          {row(newest)}
          {olderShown.map(row)}
          {olderFolded.length === 0 ? null : (
            <li>
              <DisclosureToggle
                expanded={showOlder}
                label={`Show ${olderFolded.length} older`}
                onToggle={() => setShowOlder((open) => !open)}
              />
            </li>
          )}
          {showOlder ? olderFolded.map(row) : null}
        </ol>
      )}
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        {clearedBefore === undefined || unread.length === all.length ? null : (
          <p
            className={`flex flex-wrap items-center gap-x-1 text-sm xl:any-pointer-coarse:min-h-11 ${textMutedOnCanvas}`}
          >
            <span>
              Cleared <Timestamp at={clearedBefore} />
            </span>
            <span aria-hidden>·</span>
            <Button
              aria-pressed={showCleared}
              onClick={() => setShowCleared((open) => !open)}
              variant="link"
            >
              {showCleared ? "Hide again" : "Show anyway"}
            </Button>
          </p>
        )}
        {visible.length === 0 ? null : (
          <div className="ml-auto flex items-center xl:any-pointer-coarse:min-h-11">
            <Button
              onClick={(event) => {
                armHeldClick(event);
                clear.mutate(
                  visible
                    .map(exchangeActivityAt)
                    .reduce((latest, at) => (compareTimestamps(at, latest) > 0 ? at : latest))
                );
              }}
              pending={clear.isPending}
              variant="ghost"
            >
              Clear conversation
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
