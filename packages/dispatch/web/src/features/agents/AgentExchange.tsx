import type { Agent, MessageDeliveryMode } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { artifactQueryOptions } from "../../api/queries";
import type { AgentComment, AgentCommentRow } from "../../api/read-shapes";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { Timestamp } from "../../components/list/age";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { attemptsToSession, capabilitiesForTarget, MODE_LABELS } from "../conversation/delivery";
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
import { documentItemPath } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { QuotableText } from "../threads/SelectedWordsBar";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import type { AgentReply } from "./AgentMessageComposer";
import { deliveryAttempts, replyRetry } from "./attempts";
import {
  agentReplyTo,
  answeredId,
  type PostDocument,
  retryTargetOf,
  rowPosts,
} from "./exchange-delivery";

/** Who a row's messages go to, as the delivery lines draw it: the row's own session, through
 *  `AgentName`, which names it by its current registry title. */
function rowTarget(agent: Agent): AgentPart {
  return { sessionId: agent.session_id, storedTitle: agent.title };
}

/** Quote reply on a post of a row's conversation (`threads/quote-reply.ts`): the row's composer
 *  answers that post, and the selected words' Markdown goes at the end of what it holds.
 *  Absent while the row takes no message: its session advertises no mode, or a send is out. */
export type AgentQuoteReply = (reply: AgentReply, blocks: readonly string[]) => void;

/** The shared reply, retry and quote inputs for a post and its exchange replies. */
interface AgentExchangeProps {
  agent: Agent;
  /** The document the conversation's root is on, where it is a document's comment and the row
   *  has read the document: what a reply is posted under, and the link and name its card names. */
  document:
    | (PostDocument & { readonly link: (id: string) => string; readonly name: string })
    | undefined;
  /** Holds through the conversation's re-read (`useReadBound`), of the press the retry began
   *  under. */
  holdThroughRead: (press: WritePress) => Promise<void>;
  liveAgents: readonly Agent[] | undefined;
  onQuoteReply: AgentQuoteReply | undefined;
  onReply: (reply: AgentReply) => void;
  read: AgentCommentRow;
  replyDisabled: boolean;
}

/** The link a post of the conversation names: its place on its issue, or on its document once
 *  the row has read it; a post of the direct conversation names none. */
function postLink(
  post: Pick<AgentComment, "artifact_id" | "id" | "issue_key">,
  document: AgentExchangeProps["document"]
): string | undefined {
  if (post.issue_key !== null) {
    return buildIssuePath({ id: post.id, key: post.issue_key, kind: "comment" });
  }
  return post.artifact_id === null ? undefined : document?.link(post.id);
}

/** A delivery retry stays held until the conversation read draws its new attempt, or the read
 *  deadline releases it (`useReadBound`). Root posts and replies keep the same press. A retry
 *  sends the post again to the target of its latest attempt to this row's session - a role
 *  mention's `role:<name>` among them - in the mode picked. */
function useAgentDeliveryRetry(
  agent: Agent,
  post: Pick<AgentComment, "deliveries" | "id">,
  holdThroughRead: AgentExchangeProps["holdThroughRead"]
) {
  const text = useAgentText(agent.session_id);
  const label = text.sessionText(agent.session_id, agent.title);
  const target = retryTargetOf(post.deliveries, agent.session_id);
  return useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${label} again, as ${MODE_LABELS[delivery]}`,
    onMutate: pressOfWrite,
    onSuccess: (_attempt, _delivery, press: WritePress) => holdThroughRead(press),
    method: "POST",
    write: (delivery, bounds) => api.createCommentDelivery(post.id, target, delivery, bounds),
  });
}

function AgentPostWords({
  onQuoteReply,
  post,
  replyTo,
  surface,
}: Pick<AgentExchangeProps, "onQuoteReply"> &
  Pick<ComponentProps<typeof PostBody>, "surface"> & {
    post: AgentComment;
    replyTo: AgentReply | undefined;
  }): ReactNode {
  const deleted = postDeletion(post);
  return (
    <QuotableText
      onQuote={
        onQuoteReply === undefined || deleted !== null || replyTo === undefined
          ? undefined
          : (blocks) => onQuoteReply(replyTo, blocks)
      }
    >
      <div className={textPrimaryOnCanvas}>
        <PostBody
          taskComments={WHOLE_TEXT}
          deleted={deleted}
          markdown={post.body}
          source={textSourceOf(
            "comment",
            post.id,
            post.issue_key,
            post.question_document,
            post.author.kind
          )}
          surface={surface}
          tree={post.body_tree}
          wholeText
        />
      </div>
    </QuotableText>
  );
}

function AgentExchangeReply({
  agent,
  document,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  reply,
  replyDisabled,
}: AgentExchangeProps & { reply: AgentComment }): ReactNode {
  const retry = useAgentDeliveryRetry(agent, reply, holdThroughRead);
  const posts = rowPosts(read);
  const parent = posts.find((item) => item.id === answeredId(reply));
  const answer = (read.replies ?? []).find(
    (candidate) =>
      answeredId(candidate) === reply.id &&
      candidate.author.kind === "session" &&
      candidate.author.id === agent.session_id
  );
  const attempts = attemptsToSession(reply.deliveries, agent.session_id);
  const capabilities = capabilitiesForTarget(
    retryTargetOf(reply.deliveries, agent.session_id),
    liveAgents
  );
  const replyTo = agentReplyTo(agent, read, reply, document);
  return (
    <ReplyTurn
      at={reply.created_at}
      author={reply.author}
      delivery={
        attempts.length === 0
          ? undefined
          : {
              answeredBy: answer?.author,
              attempts: deliveryAttempts(attempts, rowTarget(agent)),
              retry: replyRetry({ judged: capabilities }, retry),
              targetName: rowTarget(agent),
            }
      }
      deleted={postDeletion(reply)}
      edited={reply.edited_at}
      onReply={replyTo === undefined ? undefined : () => onReply(replyTo)}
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
                "comment",
                parent.id,
                parent.issue_key,
                parent.question_document,
                parent.author.kind
              ),
              to: postLink(parent, document),
            }
      }
      replyDisabled={replyDisabled}
      turnID={`comment:${reply.id}`}
    >
      <AgentPostWords
        onQuoteReply={onQuoteReply}
        post={reply}
        replyTo={replyTo}
        surface="agents-row-reply"
      />
    </ReplyTurn>
  );
}

export function AgentTargetedMessage({
  agent,
  document,
  holdThroughRead,
  liveAgents,
  onQuoteReply,
  onReply,
  read,
  replyDisabled,
}: AgentExchangeProps): ReactNode {
  const retry = useAgentDeliveryRetry(agent, read, holdThroughRead);
  const replies = read.replies ?? [];
  // A post that mentions this session and another shows here this session's answer alone.
  const answer = replies.find(
    (reply) => reply.author.kind === "session" && reply.author.id === agent.session_id
  );
  const replyTo = agentReplyTo(agent, read, read, document);
  return (
    <TargetedMessageCard turnID={`comment:${read.id}`}>
      <TargetedMessage
        answeredBy={answer?.author}
        capabilities={{
          judged: capabilitiesForTarget(
            retryTargetOf(read.deliveries, agent.session_id),
            liveAgents
          ),
        }}
        deleted={postDeletion(read)}
        deliveries={deliveryAttempts(
          attemptsToSession(read.deliveries, agent.session_id),
          rowTarget(agent)
        )}
        onReply={replyTo === undefined ? undefined : () => onReply(replyTo)}
        onRetry={retry.mutate}
        replyDisabled={replyDisabled}
        retrying={retry.isPending}
        targetName={rowTarget(agent)}
      >
        <p className={`flex flex-wrap items-baseline gap-x-2 text-sm ${textSecondaryOnCanvas}`}>
          <AgentName actor={read.author} className="font-semibold" inline />
          <RoleTarget target={retryTargetOf(read.deliveries, agent.session_id)} />
          <span>
            <Timestamp at={read.created_at} />
            <EditedMark at={read.edited_at} deleted={postDeletion(read)} />
          </span>
          {read.artifact_id === null || document === undefined ? null : (
            <Link className={`text-xs ${linkText} ${linkHoverText}`} to={document.link(read.id)}>
              {document.name}
            </Link>
          )}
        </p>
        <AgentPostWords
          onQuoteReply={onQuoteReply}
          post={read}
          replyTo={replyTo}
          surface="agents-row-message"
        />
      </TargetedMessage>
      {replies.length === 0 ? null : (
        <ThreadReplies>
          {replies.map((reply) => (
            <AgentExchangeReply
              agent={agent}
              document={document}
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

/** A conversation of the row whose root is a document's comment: it reads the document, which a
 *  reply is posted under and whose link it names. */
export function AgentConversation(props: Omit<AgentExchangeProps, "document">): ReactNode {
  const artifactId = props.read.artifact_id;
  const artifact = useQuery({
    ...artifactQueryOptions(artifactId ?? ""),
    enabled: artifactId !== null,
  });
  const data = artifact.data;
  const document = useMemo(
    () =>
      data === undefined
        ? undefined
        : {
            id: data.id,
            link: (id: string) => documentItemPath(data, { id, kind: "comment" }),
            name: data.name,
            project: data.project,
          },
    [data]
  );
  return <AgentTargetedMessage {...props} document={document} />;
}
