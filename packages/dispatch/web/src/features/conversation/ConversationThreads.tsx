import { pressOfWrite, type WritePress } from "@legion/design/components/focus-place";
import { textPrimaryOnCanvas } from "@legion/design/theme/shell-classes";
import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { api } from "../../api/client";
import type {
  Agent,
  MessageDelivery,
  MessageDeliveryMode,
  MessageRead,
  MessageWithTrees,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { AgentReply } from "../agents/AgentMessageComposer";
import { deliveryAttempts } from "../agents/attempts";
import { agentReplyTo } from "../agents/exchange-delivery";
import { conversationItemId } from "../issue/pins";
import { type AgentPart, useAgentText } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { postDeletion } from "../refs/post-marks";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { QuotableText } from "../threads/SelectedWordsBar";
import { threadLayout } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { useMarkThreadRead } from "../threads/useMarkThreadRead";
import { type KeyedWriteResult, useKeyedWrite } from "../writes/useKeyedWrite";
import type { ReplyTarget } from "./composer-model";
import type { MessageConversation } from "./conversation-model";
import { deliveryMode, MODE_LABELS } from "./delivery";
import { ReplyTurn, ThreadReplies } from "./ReplyTurn";
import { capabilitiesForTarget } from "./TargetedMessageDelivery";
import { useTabAgents } from "./tab-values";

export interface ConversationThreadData {
  readonly currentReplyId: string | undefined;
  readonly issueKey: string;
  readonly onQuoteReply: QuoteReply | undefined;
  readonly onReply: (target: ReplyTarget) => void;
  readonly replyDisabled: boolean;
  readonly root: MessageConversation;
}

export type TargetedThreadData =
  | ({ readonly kind: "conversation" } & ConversationThreadData)
  | ({ readonly kind: "agents" } & AgentExchangeProps);

/** The Agents exchange's replies, in the same stored order as its root card. */
export function AgentExchangeThread(props: AgentExchangeProps): ReactNode {
  const replies = props.read.replies ?? [];
  if (replies.length === 0) return null;
  return (
    <ThreadReplies>
      {replies.map((reply) => (
        <AgentExchangeReply {...props} key={reply.id} reply={reply} />
      ))}
    </ThreadReplies>
  );
}

/** A delivery's address as `AgentParts` draws it: a `session:` address is that session, drawn
 *  by `AgentName`; a role address stays text. */
export function targetPart(target: string | null): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined ? target : { sessionId, storedTitle: undefined };
}

/** The session a thread's newest attempt reached, or the target it was aimed at: what the card
 *  and its delivery lines call the recipient. */
export function recipientOf(
  deliveries: readonly MessageDelivery[],
  target: string | null
): AgentPart {
  const last = deliveries.at(-1);
  return last === undefined || last.session_id === ""
    ? targetPart(target)
    : { sessionId: last.session_id, storedTitle: undefined };
}

/** The delivery a reply into this thread inherits: the root's target, in the mode of the
 *  thread's most recent attempt (root or any reply). */
function threadDelivery(root: MessageConversation): ReplyTarget["thread"] | undefined {
  if (root.kind !== "targeted-message" || root.root.target === null) {
    return undefined;
  }
  let last: MessageDelivery | undefined;
  for (const attempt of [
    ...(root.root.deliveries ?? []),
    ...root.replies.flatMap((reply) => reply.deliveries ?? []),
  ]) {
    if (last === undefined || compareTimestamps(attempt.created_at, last.created_at) >= 0) {
      last = attempt;
    }
  }
  const mode = last === undefined ? undefined : deliveryMode(last.delivery);
  return { delivery: mode ?? "steer", target: root.root.target };
}

/** What the composer quotes when the reader replies to `message`. */
export function replyTargetFor(
  message: MessageWithTrees,
  root: MessageConversation,
  issueKey: string
): ReplyTarget {
  const thread = threadDelivery(root);
  return {
    actor: message.author,
    excerpt: message.body,
    excerptTree: message.body_tree,
    id: message.id,
    parentKind: "message",
    to: buildIssuePath({ id: message.id, key: issueKey, kind: "message" }),
    ...(thread === undefined ? {} : { thread }),
  };
}

/** Quote reply on a message's words (`threads/quote-reply.ts`): the docked composer answers
 *  `target`, and the words' Markdown blocks go at the end of what it holds. */
export type QuoteReply = (target: ReplyTarget, blocks: readonly string[]) => void;

/** A reply in a thread as the Conversation renders it: the quoted parent links to that turn,
 *  a delivered reply (a human's follow-up on a targeted thread) shows its attempt and keeps the
 *  retry row while unanswered, and every reply can be replied to, on a closed issue too. */
function ConversationReply({
  currentReplyId,
  issueKey,
  markRef,
  onQuoteReply,
  onReply,
  reply,
  replyDisabled,
  root,
}: {
  currentReplyId: string | undefined;
  issueKey: string;
  /** The shared thread read mark (`useMarkThreadRead`), on the thread's newest reply. */
  markRef?: DwellRef;
  onReply: (target: ReplyTarget) => void;
  /** Quote reply on the reply's words, in a reply to it; absent while no reply can start. */
  onQuoteReply: QuoteReply | undefined;
  reply: MessageWithTrees;
  replyDisabled: boolean;
  root: MessageConversation;
}): ReactNode {
  const agents = useTabAgents();
  const queryClient = useQueryClient();
  const text = useAgentText();
  const targetName = recipientOf(reply.deliveries ?? [], root.root.target);
  const retry = useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${text.part(targetName)} again, as ${MODE_LABELS[delivery]}`,
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ["issue-messages", issueKey] }),
    method: "POST",
    write: (delivery, bounds) => api.createMessageDelivery(reply.id, delivery, bounds),
  });
  const capabilities = capabilitiesForTarget(root.root.target, agents);
  const lastAttempt = (reply.deliveries ?? []).at(-1);
  const answer = root.replies.find(
    (candidate) => candidate.in_reply_to === reply.id && candidate.author.kind === "session"
  );
  const parent = [root.root, ...root.replies].find((node) => node.id === reply.in_reply_to);
  return (
    <ReplyTurn
      reference={{ id: reply.id, key: issueKey, kind: "message" }}
      at={reply.created_at}
      author={reply.author}
      current={reply.id === currentReplyId}
      deleted={postDeletion(reply)}
      edited={reply.edited_at}
      markRef={markRef}
      delivery={
        lastAttempt === undefined
          ? undefined
          : {
              answeredBy: answer?.author,
              attempts: deliveryAttempts(reply.deliveries ?? [], targetName),
              retry: {
                canAside: capabilities?.includes("aside") !== false,
                canBtw: capabilities?.includes("btw") !== false,
                canSteer: capabilities?.includes("steer") !== false,
                onRetry: retry.mutate,
                retrying: retry.isPending,
              },
              targetName,
            }
      }
      onReply={() => onReply(replyTargetFor(reply, root, issueKey))}
      quote={{
        author: parent?.author,
        block: reply.reply_block,
        deleted: postDeletion(parent),
        edited: parent?.edited_at,
        excerpt: parent?.body ?? "",
        excerptTree: parent?.body_tree,
        source: textSourceOf("message", parent?.id, issueKey),
        to:
          reply.in_reply_to === null
            ? undefined
            : buildIssuePath({ id: reply.in_reply_to, key: issueKey, kind: "message" }),
      }}
      replyDisabled={replyDisabled}
      turnID={conversationItemId("message", reply.id)}
    >
      <QuotableText
        onQuote={
          onQuoteReply === undefined || postDeletion(reply) !== null
            ? undefined
            : (blocks) => onQuoteReply(replyTargetFor(reply, root, issueKey), blocks)
        }
      >
        <PostBody
          deleted={postDeletion(reply)}
          markdown={reply.body}
          source={textSourceOf("message", reply.id, issueKey)}
          surface="conversation-reply"
          tree={reply.body_tree}
        />
      </QuotableText>
    </ReplyTurn>
  );
}

export function ConversationThread({
  currentReplyId,
  issueKey,
  onQuoteReply,
  onReply,
  replyDisabled,
  root,
}: ConversationThreadData): ReactNode {
  // The shared thread read mark: the thread is read once its newest reply has been on screen.
  // It watches that reply's own element, so a thread taller than the screen still clears.
  const newest = root.replies.at(-1);
  const markRef = useMarkThreadRead({
    enabled: true,
    newestShownAt: newest?.created_at,
    owner: { issue: issueKey },
    threadId: root.root.id,
  }).ref;
  // A thread in the Conversation folds nothing: the reader's order alone places its replies
  // (`features/threads/thread-layout.ts`).
  const [threadOrder] = useThreadOrder();
  const { shown } = threadLayout({ collapse: false, order: threadOrder, replies: root.replies });
  if (root.replies.length === 0) return null;
  return (
    <ThreadReplies>
      {shown.map((reply) => (
        <ConversationReply
          currentReplyId={currentReplyId}
          issueKey={issueKey}
          key={reply.id}
          markRef={reply === newest ? markRef : undefined}
          onQuoteReply={onQuoteReply}
          onReply={onReply}
          reply={reply}
          replyDisabled={replyDisabled}
          root={root}
        />
      ))}
    </ThreadReplies>
  );
}

/** Who a row's messages go to, as the delivery lines draw it: the row's own session, through
 *  `AgentName`, which names it by its current registry title. */
export function rowTarget(agent: Agent): AgentPart {
  return { sessionId: agent.session_id, storedTitle: agent.title };
}

/** Quote reply on a message of a row's conversation (`threads/quote-reply.ts`): the row's composer
 *  answers that message, and the selected words' Markdown goes at the end of what it holds.
 *  Absent while the row takes no message: its session advertises no mode, or a send is out. */
export type AgentQuoteReply = (reply: AgentReply, blocks: readonly string[]) => void;

/** The shared reply, retry and quote inputs for a message and its exchange replies. */
export interface AgentExchangeProps {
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
export function useAgentDeliveryRetry(
  agent: Agent,
  messageId: string,
  holdThroughRead: AgentExchangeProps["holdThroughRead"]
): KeyedWriteResult<MessageDelivery, MessageDeliveryMode, WritePress> {
  const text = useAgentText();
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
              attempts: deliveryAttempts(reply.deliveries ?? [], rowTarget(agent)),
              retry: {
                canAside: capabilities?.includes("aside") !== false,
                canBtw: capabilities?.includes("btw") !== false,
                canSteer: capabilities?.includes("steer") !== false,
                onRetry: retry.mutate,
                retrying: retry.isPending,
              },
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
              source: textSourceOf("message", parent.id, parent.issue_key),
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
            deleted={postDeletion(reply)}
            markdown={reply.body}
            source={textSourceOf("message", reply.id, reply.issue_key)}
            surface="agents-row-reply"
            tree={reply.body_tree}
          />
        </div>
      </QuotableText>
    </ReplyTurn>
  );
}
