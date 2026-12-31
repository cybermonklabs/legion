import {
  DELETED_POST_DELIVERY_ERROR,
  sendNeverTried,
} from "@legion/contracts/dispatch-api-constants";
import { MENTION_SIGN } from "@legion/contracts/dispatch-mention-sign";
import { isMentionWords } from "@legion/contracts/dispatch-mentions";
import { Button } from "@legion/design/ui";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type {
  Actor,
  Artifact,
  CommentWithTrees,
  MessageDelivery,
  MessageDeliveryMode,
  MessageWithTrees,
} from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PinButton } from "../../components/PinButton";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { useSending } from "../../hooks/useSending";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { compareTimestamps } from "../../lib/timestamps";
import { surfaceMutedHoverBg } from "../../theme/classes";
import {
  linkText,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { deliveryAttempts, replyRetry } from "../agents/attempts";
import { ASK_LINK_WORDS } from "../ask-body/ask-body-words";
import { conversationItemId } from "../issue/pins";
import { ThreadCard } from "../margin/ThreadCard";
import type { CommentActionFailure } from "../margin/useCommentActionQueue";
import type { Thread as CommentThread } from "../margin/useMarginItems";
import {
  AgentName,
  type AgentPart,
  AgentParts,
  type AgentText,
  useAgentText,
} from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import {
  linkMarkOf,
  linkWordsAt,
  type MarkdownRendering,
  renderWithEngine,
} from "../refs/markdown-engine";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { documentItemPath, nodeRouteFromHref } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { threadLayout } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { useMarkThreadRead } from "../threads/useMarkThreadRead";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { Avatar } from "./Avatar";
import type { ReplyTarget } from "./composer-model";
import {
  type CommentDeliveryAttempt,
  type Conversation,
  commentDeliveries,
  type MessageConversation,
} from "./conversation-model";
import { DeliveryRecipient } from "./DeliveryRecipient";
import {
  deliveryMode,
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  isSafeRetry,
  keptForRole,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  takenLater,
  withGuidance,
} from "./delivery";
import { ReplyButton } from "./ReplyButton";
import { ReplyTurn, ThreadReplies, TurnActions } from "./ReplyTurn";
import type { SaveCommentEdit } from "./send-request";
import {
  capabilitiesForTarget,
  RoleTarget,
  TargetedMessage,
  TargetedMessageCard,
} from "./TargetedMessageCard";
import { useTabAgents, useUnread } from "./tab-values";
import { phoneThreadComposerKey, threadReplySendKey } from "./usePhoneThread";

function targetPart(target: string | null, storedTitles?: ReadonlyMap<string, string>): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined
    ? target
    : { sessionId, storedTitle: storedTitles?.get(sessionId) };
}

function recipientOf(deliveries: readonly MessageDelivery[], target: string | null): AgentPart {
  const last = deliveries.at(-1);
  return last === undefined || last.session_id === ""
    ? targetPart(target)
    : { sessionId: last.session_id, storedTitle: undefined };
}

function useDeliveryRetry(
  issueKey: string,
  messageId: string,
  targetName: AgentPart,
  text: Pick<AgentText, "part">
) {
  const messagesKey = ["issue-messages", issueKey];
  const [, holdThroughRead] = useReadBound(messagesKey);
  const queryClient = useQueryClient();
  return useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${text.part(targetName)} again, as ${MODE_LABELS[delivery]}`,
    onMutate: pressOfWrite,
    onSuccess: (_attempt, _delivery, press: WritePress) =>
      holdThroughRead(invalidateWaitingForPaused(queryClient, messagesKey), press),
    method: "POST",
    write: (delivery, bounds) => api.createMessageDelivery(messageId, delivery, bounds),
  });
}

const CORNER_MARK = "absolute -top-2 right-2 z-(--layer-rail-overlap)";

export function UnreadMark({ at, corner = false }: { at: string; corner?: boolean }): ReactNode {
  const unread = useUnread(at);
  if (!unread) return null;
  const mark = (
    <span
      className={`inline-flex h-5 shrink-0 items-center self-center rounded-full px-2 text-xs font-semibold ${surfaceMutedBg} ${linkText}`}
    >
      New
    </span>
  );
  return corner ? <div className={CORNER_MARK}>{mark}</div> : mark;
}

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

function replyTargetFor(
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
    questionDocument: message.question_document,
    to: buildIssuePath({ id: message.id, key: issueKey, kind: "message" }),
    ...(thread === undefined ? {} : { thread }),
  };
}

export type QuoteReply = (target: ReplyTarget, blocks: readonly string[]) => void;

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
  markRef?: DwellRef;
  onReply: (target: ReplyTarget) => void;
  onQuoteReply: QuoteReply | undefined;
  reply: MessageWithTrees;
  replyDisabled: boolean;
  root: MessageConversation;
}): ReactNode {
  const text = useAgentText(reply, root.root.target);
  const targetName = recipientOf(reply.deliveries ?? [], root.root.target);
  const retry = useDeliveryRetry(issueKey, reply.id, targetName, text);
  const lastAttempt = (reply.deliveries ?? []).at(-1);
  const answer = root.replies.find(
    (candidate) => candidate.in_reply_to === reply.id && candidate.author.kind === "session"
  );
  const parent = [root.root, ...root.replies].find((node) => node.id === reply.in_reply_to);
  return (
    <ReplyTurn
      at={reply.created_at}
      author={reply.author}
      copyRoute={{ id: reply.id, key: issueKey, kind: "message" }}
      current={reply.id === currentReplyId}
      deleted={postDeletion(reply)}
      edited={reply.edited_at}
      markRef={markRef}
      delivery={
        lastAttempt === undefined
          ? undefined
          : {
              answeredBy: answer?.author,
              attempts: deliveryAttempts(reply.deliveries ?? [], targetName, root.root.target),
              retry: replyRetry({ tabTarget: root.root.target }, retry),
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
        source: textSourceOf("message", parent?.id, issueKey, parent?.question_document),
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
          taskComments={WHOLE_TEXT}
          deleted={postDeletion(reply)}
          markdown={reply.body}
          source={textSourceOf("message", reply.id, issueKey, reply.question_document)}
          surface="conversation-reply"
          tree={reply.body_tree}
          wholeText
        />
      </QuotableText>
    </ReplyTurn>
  );
}

function Thread({
  currentReplyId,
  issueKey,
  onQuoteReply,
  onReply,
  replyDisabled,
  root,
}: {
  currentReplyId: string | undefined;
  issueKey: string;
  onQuoteReply: QuoteReply | undefined;
  onReply: (target: ReplyTarget) => void;
  replyDisabled: boolean;
  root: MessageConversation;
}): ReactNode {
  const newest = root.replies.at(-1);
  const markRef = useMarkThreadRead({
    enabled: true,
    newestShownAt: newest?.created_at,
    owner: { issue: issueKey },
    threadId: root.root.id,
  }).ref;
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

export function TurnPin({ onPin, pinned }: { onPin: () => void; pinned: boolean }): ReactNode {
  return <PinButton label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} quiet />;
}

export function AvatarTurn({
  children,
  current,
  id,
  register,
}: {
  children: ReactNode;
  current: boolean;
  id: string;
  register?: DwellRef;
}): ReactNode {
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`group mt-2 rounded-lg px-2 py-1 ${surfaceMutedHoverBg}`}
      data-turn={id}
      ref={register}
    >
      {children}
    </li>
  );
}

export function AvatarTurnLine({
  author,
  children,
}: {
  author: Actor;
  children: ReactNode;
}): ReactNode {
  return (
    <div className="flex gap-3">
      <Avatar actor={author} />
      {children}
    </div>
  );
}

export function AvatarTurnText({ children }: { children: ReactNode }): ReactNode {
  return <div className="min-w-0 flex-1">{children}</div>;
}

function MessageByline({
  children,
  item,
  layout,
}: {
  children?: ReactNode;
  item: MessageConversation;
  layout: string;
}): ReactNode {
  const message = item.root;
  const firstScreen = useTurnFirstScreen();
  return (
    <p className={`${layout} text-sm ${textSecondaryOnSurface}`}>
      <AgentName actor={message.author} className="font-semibold" inline />
      <RoleTarget target={message.target} />
      <span {...firstScreen}>
        <Timestamp at={message.created_at} />
        <EditedMark at={message.edited_at} deleted={postDeletion(message)} />
      </span>
      {children}
      <UnreadMark at={item.at} />
    </p>
  );
}

function MessageTurnText({
  issueKey,
  item,
  onQuoteReply,
}: {
  issueKey: string;
  item: Extract<Conversation, { kind: "message" | "targeted-message" }>;
  onQuoteReply: QuoteReply | undefined;
}): ReactNode {
  const deleted = postDeletion(item.root);
  const source = textSourceOf("message", item.root.id, issueKey, item.root.question_document);
  return (
    <QuotableText
      onQuote={
        onQuoteReply === undefined || deleted !== null
          ? undefined
          : (blocks) => onQuoteReply(replyTargetFor(item.root, item, issueKey), blocks)
      }
    >
      {item.kind === "message" ? (
        <PostBody
          taskComments={WHOLE_TEXT}
          deleted={deleted}
          markdown={item.root.body}
          source={source}
          surface="conversation-message"
          tree={item.root.body_tree}
          wholeText
        />
      ) : (
        <PostBody
          taskComments={WHOLE_TEXT}
          deleted={deleted}
          markdown={item.root.body}
          source={source}
          surface="conversation-targeted-message"
          tree={item.root.body_tree}
          wholeText
        />
      )}
    </QuotableText>
  );
}

export function MessageTurn({
  current,
  currentReplyId,

  issueKey,
  item,
  onPin,
  onQuoteReply,
  onReply,
  pinned,
  register,
  replyDisabled,
}: {
  current: boolean;
  currentReplyId: string | undefined;

  issueKey: string;
  item: Extract<Conversation, { kind: "message" }>;
  onPin: () => void;
  onQuoteReply: QuoteReply | undefined;
  onReply: (target: ReplyTarget) => void;
  pinned: boolean;
  register?: DwellRef;
  replyDisabled: boolean;
}): ReactNode {
  return (
    <AvatarTurn current={current} id={item.id} register={register}>
      <AvatarTurnLine author={item.root.author}>
        <AvatarTurnText>
          <MessageByline item={item} layout="flex items-baseline gap-2" />
          <MessageTurnText issueKey={issueKey} item={item} onQuoteReply={onQuoteReply} />
        </AvatarTurnText>
        <TurnActions>
          <CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "message" }} />
          {postDeletion(item.root) === null ? (
            <ReplyButton
              disabled={replyDisabled}
              onClick={() => onReply(replyTargetFor(item.root, item, issueKey))}
            />
          ) : null}
          <TurnPin onPin={onPin} pinned={pinned} />
        </TurnActions>
      </AvatarTurnLine>
      <Thread
        currentReplyId={currentReplyId}
        issueKey={issueKey}
        onQuoteReply={onQuoteReply}
        onReply={onReply}
        replyDisabled={replyDisabled}
        root={item}
      />
    </AvatarTurn>
  );
}

function commentReplyTarget(
  comment: CommentWithTrees,
  text: Pick<AgentText, "sessionText">,
  issueKey: string
): ReplyTarget {
  const author = comment.author;
  const targets =
    author.kind === "session"
      ? [`session:${author.id}`]
      : (comment.mentions ?? []).map((mention) => mention.target);
  const mentions = [...new Set(targets)].map((target) => {
    const sessionId = sessionOfAddress(target);
    return {
      target,
      title:
        sessionId === undefined
          ? target.slice("role:".length)
          : text.sessionText(sessionId, undefined),
    };
  });
  return {
    actor: author,
    excerpt: comment.body,
    excerptTree: comment.body_tree,
    id: comment.id,
    mentions,
    parentKind: "comment",
    questionDocument: comment.question_document,
    to: buildIssuePath({ id: comment.id, key: issueKey, kind: "comment" }),
  };
}

function storedMentionTitles(
  parsed: MarkdownRendering["parsed"]
): ReadonlyMap<string, string> | undefined {
  if (parsed === undefined) return undefined;
  const titles = new Map<string, string>();
  let readTo = 0;
  parsed.descendants((node, position, parent, index) => {
    if (position < readTo || node.type.spec.code === true) return false;
    const link = linkMarkOf(node);
    const href = link?.attrs.href;
    if (link === undefined || typeof href !== "string" || parent === null) return;
    const written = linkWordsAt(parent, index, link);
    readTo = position + written.words.length;
    const route = nodeRouteFromHref(href);
    if (route?.kind !== "agent-session" || !isMentionWords(written.words, written.formatting))
      return;
    const title = written.words.slice(MENTION_SIGN.length).trim();
    if (title !== "" && !titles.has(route.session)) titles.set(route.session, title);
  });
  return titles.size === 0 ? undefined : titles;
}

function CommentDeliveryList({
  comment,
  deleted,
  deliveries,
  onRetry,
  retrying,
}: {
  comment: Pick<CommentWithTrees, "body" | "body_tree">;
  deleted: PostDeletion | null;
  deliveries: readonly CommentDeliveryAttempt[];
  onRetry: (delivery: CommentDeliveryAttempt, recipient: AgentPart) => void;
  retrying: boolean;
}): ReactNode {
  const agents = useTabAgents();
  const [mentionTitles, setMentionTitles] = useState<ReadonlyMap<string, string>>();
  useLayoutEffect(
    () =>
      renderWithEngine(comment.body, comment.body_tree, "space", "text", ({ parsed, pending }) => {
        setMentionTitles(pending ? undefined : storedMentionTitles(parsed));
      }),
    [comment.body, comment.body_tree]
  );
  const offered = resendable(deleted);
  return (
    <ul
      aria-label="Mention deliveries"
      className={`mt-2 space-y-1 text-xs [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}
    >
      {deliveries.map((delivery) => {
        const capabilities = capabilitiesForTarget(delivery.target, agents);
        const outcome = {
          state: delivery.state,
          createdAt: delivery.created_at,
          duplicate: delivery.duplicate,
          answeredWithError: delivery.answeredWithError,
          error: delivery.error,
          neverTried: sendNeverTried(delivery),
          takenLater: takenLater(delivery, deliveries),
        };
        const safeRetry = offered && isSafeRetry(outcome);
        const canRetry = capabilities === undefined || capabilities.includes(delivery.delivery);
        const guidance = offered ? failureGuidance(outcome, "mention") : undefined;
        const recipient = targetPart(delivery.target, mentionTitles);
        const ended = delivery.state === "failed" && delivery.error === DELETED_POST_DELIVERY_ERROR;
        const failure =
          delivery.error === null || ended ? undefined : failedSendWords(delivery.error, delivery);
        return (
          <li
            className="flex flex-wrap items-center gap-x-2"
            key={`${delivery.target}:${delivery.attempt}`}
          >
            <span>
              <DeliveryRecipient reached={delivery.session_id} recipient={recipient} /> ·{" "}
              {delivery.state === "queued" ? (
                <AgentParts
                  parts={queuedAttemptParts(
                    recipient,
                    keptForRole(delivery.target, delivery.session_id)
                  )}
                />
              ) : delivery.duplicate === true ? (
                duplicateText
              ) : ended ? (
                endedByDeleteText
              ) : (
                delivery.state
              )}
              {failure === undefined
                ? ""
                : ` · ${guidance === undefined ? failure : withGuidance(failure, guidance)}`}
              {delivery.error === null && guidance !== undefined ? ` · ${guidance}` : ""}
            </span>
            {!canRetry || !safeRetry ? null : (
              <div className="flex min-h-8 any-pointer-coarse:min-h-11">
                <Button
                  onClick={(event) => {
                    armHeldClick(event);
                    onRetry(delivery, recipient);
                  }}
                  pending={retrying}
                  variant="link"
                  wrap
                >
                  {retrying ? "Retrying…" : "Retry"}
                </Button>
              </div>
            )}
            {canRetry ? null : (
              <span className={textMutedOnSurface}>
                <AgentParts
                  parts={[recipient, ` no longer supports ${MODE_LABELS[delivery.delivery]}.`]}
                />
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

export type IssueDocumentAddress = Pick<
  Artifact,
  "id" | "issue_key" | "kind" | "primary" | "project" | "session_id" | "slug"
>;

export function CommentTurn({
  actionFailure,
  issueArtifacts,
  composerClassName,
  current,
  currentReplyId,
  editingCommentId,
  expanded,
  forceExpanded = false,
  hideReplyComposer = false,
  hideUnreadMark = false,
  isClosed,
  isPhone = false,
  issueKey,
  item,
  onAction,
  onEditingChange,
  onPhoneThreadToggle,
  onPin,
  onReply,
  onRetryAction,
  pendingAction,
  pinned,
  register,
  replyDisabled,
  sendKey,
  setExpanded,
  viewerLogin,
}: {
  actionFailure: CommentActionFailure | undefined;
  issueArtifacts: ReadonlyMap<string, IssueDocumentAddress>;
  composerClassName?: string;
  current: boolean;
  currentReplyId: string | undefined;
  editingCommentId: string | undefined;
  expanded: boolean;
  forceExpanded?: boolean;
  hideReplyComposer?: boolean;
  hideUnreadMark?: boolean;
  isClosed: boolean;
  isPhone?: boolean;
  issueKey: string;
  item: Extract<Conversation, { kind: "comment" }>;
  onAction: (id: string, kind: "accept" | "reject" | "resolve" | "reopen") => void;
  onEditingChange: (id: string | undefined) => void;
  onPhoneThreadToggle?: () => void;
  onPin: () => void;
  onReply: (target: ReplyTarget) => boolean;
  onRetryAction: () => void;
  pendingAction: boolean;
  pinned: boolean;
  register?: DwellRef;
  replyDisabled: boolean;
  sendKey: MutationKey;
  setExpanded: (expanded: boolean) => void;
  viewerLogin: string;
}): ReactNode {
  const queryClient = useQueryClient();
  const agentText = useAgentText(item);
  const [savingCommentEditId, setSavingCommentEditId] = useState<string>();
  const editComment = useCallback<SaveCommentEdit>(
    async (id, save) => {
      setSavingCommentEditId(id);
      try {
        const comment = await save();
        await readAfterOwnEdit(queryClient, ["comments", issueKey], id);
        return comment;
      } finally {
        setSavingCommentEditId(undefined);
      }
    },
    [issueKey, queryClient]
  );
  const replySendKey = useMemo(
    () => threadReplySendKey(sendKey, item.root.id),
    [item.root.id, sendKey]
  );
  const { sending: replySending, sendingNow: replySendingNow } = useSending(replySendKey, {
    untilDeadline: true,
  });
  const retryGuard = useSubmitGuard();
  const retry = useKeyedWrite({
    label: ({ delivery, recipient }: { delivery: CommentDeliveryAttempt; recipient: AgentPart }) =>
      `Delivery of the comment to ${agentText.part(recipient)} again, as ${MODE_LABELS[delivery.delivery]}`,
    onSettled: () => retryGuard.release(),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] }),
    method: "POST",
    write: ({ delivery }, bounds) =>
      api.createCommentDelivery(delivery.comment_id, delivery.target, delivery.delivery, bounds),
  });
  const thread: CommentThread = {
    anchor: item.root.anchor,
    key: item.root.id,
    lastReplyAt: item.replies.at(-1)?.created_at,
    replies: [...item.replies],
    resolved: item.root.resolved,
    root: { comment: item.root, kind: "comment" },
  };
  const deliveriesFor = (commentId: string): readonly CommentDeliveryAttempt[] =>
    commentDeliveries(
      (commentId === item.root.id
        ? item.root
        : item.replies.find((reply) => reply.id === commentId)
      )?.deliveries ?? []
    );
  const anchorArtifact =
    item.root.anchor === null ? undefined : issueArtifacts.get(item.root.anchor.artifact_id);
  const artifactSlug = anchorArtifact?.slug;
  const currentExpanded = forceExpanded || expanded;
  const toggleThread = () => {
    if (currentExpanded && replySendingNow()) return;
    if (forceExpanded || (isPhone && !expanded)) {
      onPhoneThreadToggle?.();
      return;
    }
    setExpanded(!expanded);
  };
  const quoteReply = (blocks: readonly string[]) => {
    if (isPhone) {
      if (onReply(commentReplyTarget(item.root, agentText, issueKey))) {
        quoteInto(phoneThreadComposerKey(sendKey), blocks);
      }
      return;
    }
    if (hideReplyComposer) {
      quoteInto(sendKey, blocks);
      return;
    }
    if (!currentExpanded) setExpanded(true);
    quoteInto(replySendKey, blocks);
  };
  return (
    <li
      aria-current={current ? "true" : undefined}
      className="relative my-2"
      data-turn={item.id}
      ref={register}
    >
      {hideUnreadMark ? null : <UnreadMark at={item.at} corner />}
      <ThreadCard
        actionFailure={actionFailure}
        artifactSlug={artifactSlug}
        composerClassName={composerClassName}
        currentReplyId={currentReplyId}
        expanded={currentExpanded}
        hovered={false}
        hideReplyComposer={hideReplyComposer}
        isClosed={isClosed}
        editingCommentId={editingCommentId}
        savingCommentEditId={savingCommentEditId}
        onAction={onAction}
        onEdit={editComment}
        onEditingChange={onEditingChange}
        onRetryAction={onRetryAction}
        onQuoteReply={replyDisabled ? null : quoteReply}
        onToggle={toggleThread}
        owner={{ key: issueKey, kind: "issue" }}
        pendingAction={pendingAction}
        pulseOrphanBlock={false}
        reopenControl="Expand thread"
        replyMutationKey={replySendKey}
        showReference={false}
        renderDeliveries={(comment) => {
          const deliveries = deliveriesFor(comment.id);
          return deliveries.length === 0 ? null : (
            <CommentDeliveryList
              comment={comment}
              deleted={postDeletion(comment)}
              deliveries={deliveries}
              onRetry={(delivery, recipient) =>
                retryGuard.guard(() => retry.mutate({ delivery, recipient }))
              }
              retrying={retry.isPending}
            />
          );
        }}
        thread={thread}
        viewerLogin={viewerLogin}
      />
      {item.root.anchor === null || anchorArtifact === undefined ? null : (
        <Link
          className={`ml-3 text-sm ${linkText}`}
          to={documentItemPath(anchorArtifact, { id: item.root.id, kind: "comment" })}
        >
          {ASK_LINK_WORDS.open_in_document}
        </Link>
      )}
      <div className="flex flex-wrap justify-end gap-1 any-pointer-coarse:min-h-11">
        {forceExpanded ? null : (
          <div className="flex min-h-9 self-center md:min-h-7 any-pointer-coarse:min-h-11">
            <Button
              aria-expanded={currentExpanded}
              onClick={toggleThread}
              pending={currentExpanded && replySending}
              variant="link"
              wrap
            >
              {currentExpanded ? "Collapse thread" : "Expand thread"}
            </Button>
          </div>
        )}
        <CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "comment" }} />
        {postDeletion(item.root) === null ? (
          <ReplyButton
            comment={item.root.id}
            disabled={replyDisabled}
            onClick={() => {
              if (onReply(commentReplyTarget(item.root, agentText, issueKey)) && !isPhone) {
                setExpanded(true);
              }
            }}
          />
        ) : null}
        <TurnPin onPin={onPin} pinned={pinned} />
      </div>
    </li>
  );
}

export function TargetedMessageTurn({
  current,
  currentReplyId,
  issueKey,
  item,
  onQuoteReply,
  onReply,
  register,
  replyDisabled,
}: {
  current: boolean;
  currentReplyId: string | undefined;
  issueKey: string;
  item: Extract<Conversation, { kind: "targeted-message" }>;
  onQuoteReply: QuoteReply | undefined;
  onReply: (target: ReplyTarget) => void;
  register?: DwellRef;
  replyDisabled: boolean;
}): ReactNode {
  const text = useAgentText(item.root);
  const targetName = recipientOf(item.root.deliveries ?? [], item.root.target);
  const retry = useDeliveryRetry(issueKey, item.root.id, targetName, text);

  return (
    <TargetedMessageCard current={current} register={register} turnID={item.id}>
      <TargetedMessage
        answeredBy={item.answer?.author}
        author={item.root.author}
        capabilities={{ tabTarget: item.root.target }}
        deleted={postDeletion(item.root)}
        deliveries={deliveryAttempts(item.root.deliveries ?? [], targetName, item.root.target)}
        onReply={() => onReply(replyTargetFor(item.root, item, issueKey))}
        onRetry={retry.mutate}
        replyDisabled={replyDisabled}
        retrying={retry.isPending}
        targetName={targetName}
      >
        <MessageByline item={item} layout="flex flex-wrap items-center gap-x-2">
          <CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "message" }} />
        </MessageByline>
        <MessageTurnText issueKey={issueKey} item={item} onQuoteReply={onQuoteReply} />
      </TargetedMessage>
      <Thread
        currentReplyId={currentReplyId}
        issueKey={issueKey}
        onQuoteReply={onQuoteReply}
        onReply={onReply}
        replyDisabled={replyDisabled}
        root={item}
      />
    </TargetedMessageCard>
  );
}
