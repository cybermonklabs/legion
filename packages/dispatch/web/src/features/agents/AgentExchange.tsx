import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { Agent, MessageDeliveryMode, MessageRead, MessageWithTrees } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { Timestamp } from "../../components/list/age";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { capabilitiesForTarget, MODE_LABELS } from "../conversation/delivery";
import { ReplyTurn, ThreadReplies } from "../conversation/ReplyTurn";
import {
  RoleTarget,
  TargetedMessage,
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

/** Who a row's messages go to, as the delivery lines draw it: the row's own session, through
 *  `AgentName`, which names it by its current registry title. */
function rowTarget(agent: Agent): AgentPart {
  return { sessionId: agent.session_id, storedTitle: agent.title };
}

/** Quote reply on a message of a row's conversation (`threads/quote-reply.ts`): the row's composer
 *  answers that message, and the selected words' Markdown goes at the end of what it holds.
 *  Absent while the row takes no message: its session advertises no mode, or a send is out. */
export type AgentQuoteReply = (reply: AgentReply, blocks: readonly string[]) => void;

/** The shared reply, retry and quote inputs for a message and its exchange replies. */
interface AgentExchangeProps {
  agent: Agent;
  /** Holds through the conversation's re-read (`useReadBound`), of the press the retry began
   *  under. */
  holdThroughRead: (press: WritePress) => Promise<void>;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  read: MessageRead;
  replyDisabled: boolean;
}

/** A delivery retry stays held until the conversation read draws its new attempt, or the read
 *  deadline releases it (`useReadBound`). Root messages and replies keep the same press. */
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
                parent.question_document,
                parent.author.kind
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
            source={textSourceOf(
              "message",
              reply.id,
              reply.issue_key,
              reply.question_document,
              reply.author.kind
            )}
            surface="agents-row-reply"
            tree={reply.body_tree}
            wholeText
          />
        </div>
      </QuotableText>
    </ReplyTurn>
  );
}

export function AgentTargetedMessage({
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
    <TargetedMessageCard turnID={`message:${read.message.id}`}>
      <TargetedMessage
        answeredBy={answer?.author}
        capabilities={{ judged: capabilitiesForTarget(read.message.target, liveAgents) }}
        deleted={postDeletion(read.message)}
        deliveries={deliveryAttempts(
          read.message.deliveries ?? [],
          rowTarget(agent),
          read.message.target
        )}
        onReply={() => onReply(agentReplyTo(agent, read, read.message))}
        onRetry={retry.mutate}
        replyDisabled={replyDisabled}
        retrying={retry.isPending}
        targetName={rowTarget(agent)}
      >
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
                read.message.question_document,
                read.message.author.kind
              )}
              surface="agents-row-message"
              tree={read.message.body_tree}
              wholeText
            />
          </div>
        </QuotableText>
      </TargetedMessage>
      {replies.length === 0 ? null : (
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
      )}
    </TargetedMessageCard>
  );
}
