import { Button } from "@legion/design/ui";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { Actor, Artifact } from "../../api/types";
import { PinButton } from "../../components/PinButton";
import { useSending } from "../../hooks/useSending";
import { surfaceMutedHoverBg } from "../../theme/classes";
import { linkText, surfaceMutedBg } from "../../theme/shell-classes";
import { ASK_LINK_WORDS } from "../ask-body/ask-body-words";
import { ThreadCard } from "../margin/ThreadCard";
import type { CommentActionFailure } from "../margin/useCommentActionQueue";
import type { Thread as CommentThread, ThreadComment } from "../margin/useMarginItems";
import { type AgentText, useAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { postDeletion } from "../refs/post-marks";
import { documentItemPath } from "../refs/routes";
import type { DwellRef } from "../shell/useDwell";
import { quoteInto } from "../threads/quote-reply";
import { Avatar } from "./Avatar";
import { CommentDeliveryList, useMentionRetry } from "./CommentDeliveryList";
import { agentThreadOf, type BeginReply, type ReplyTarget, replyTargets } from "./composer-model";
import { type Conversation, targetHasPost } from "./conversation-model";
import { type CommentDeliveryAttempt, commentDeliveries } from "./delivery";
import { ReplyButton } from "./ReplyButton";
import type { SaveCommentEdit } from "./send-request";
import { useUnread } from "./tab-values";
import { phoneThreadComposerKey, threadReplySendKey } from "./usePhoneThread";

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

export type QuoteReply = (target: ReplyTarget, blocks: readonly string[]) => void;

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

function replyToReplyTarget(
  reply: ThreadComment,
  root: string,
  thread: ReplyTarget["thread"],
  issueKey: string
): ReplyTarget {
  return {
    actor: reply.author,
    excerpt: reply.body,
    excerptTree: reply.body_tree,
    id: reply.id,
    parentKind: "comment",
    questionDocument: reply.question_document,
    root,
    ...(thread === undefined ? {} : { thread }),
    to: buildIssuePath({ id: reply.id, key: issueKey, kind: "comment" }),
  };
}

function commentReplyTarget(
  { replies, root: comment }: Extract<Conversation, { kind: "comment" }>,
  text: Pick<AgentText, "sessionText">,
  issueKey: string
): ReplyTarget {
  const author = comment.author;
  const base = {
    actor: author,
    excerpt: comment.body,
    excerptTree: comment.body_tree,
    id: comment.id,
    parentKind: "comment" as const,
    questionDocument: comment.question_document,
    to: buildIssuePath({ id: comment.id, key: issueKey, kind: "comment" }),
  };
  const thread = agentThreadOf(comment, [comment, ...replies]);
  if (thread !== undefined) return { ...base, thread };
  const targets = author.kind === "session" ? [`session:${author.id}`] : replyTargets(comment);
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
  return { ...base, mentions };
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
  onReply: BeginReply;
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
  const commentsKey = ["comments", issueKey];
  const [, holdThroughRead] = useReadBound(commentsKey);
  const retry = useMentionRetry(agentText, (_attempt, press) =>
    holdThroughRead(invalidateWaitingForPaused(queryClient, commentsKey), press)
  );
  const thread: CommentThread = {
    anchor: item.root.anchor,
    key: item.root.id,
    lastReplyAt: item.replies.at(-1)?.created_at,
    replies: [...item.replies],
    resolved: item.root.resolved,
    root: { comment: item.root, kind: "comment" },
  };
  const party = useMemo(
    () => agentThreadOf(item.root, [item.root, ...item.replies]),
    [item.replies, item.root]
  );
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
  const quoteReply = (blocks: readonly string[], reply?: ThreadComment) => {
    if (isPhone || reply !== undefined || hideReplyComposer) {
      const target =
        reply === undefined
          ? commentReplyTarget(item, agentText, issueKey)
          : replyToReplyTarget(reply, item.root.id, party, issueKey);
      if (onReply(target, "quote")) {
        quoteInto(isPhone ? phoneThreadComposerKey(sendKey) : sendKey, blocks);
      }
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
        replyToReply={
          item.root.moved === true || party !== undefined
            ? {
                disabled: replyDisabled,
                press: (reply) =>
                  onReply(replyToReplyTarget(reply, item.root.id, party, issueKey), "press"),
                quote: (reply, blocks) => quoteReply(blocks, reply),
              }
            : undefined
        }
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
              hasPost={(attempt) => targetHasPost(comment, attempt, item.replies)}
              onRetry={retry.press}
              retrying={retry.retrying}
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
              if (onReply(commentReplyTarget(item, agentText, issueKey), "press") && !isPhone) {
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
