import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import { MENTION_SIGN } from "@legion/contracts/dispatch-mention-sign";
import { isMentionWords } from "@legion/contracts/dispatch-mentions";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import type { Actor, Artifact, CommentWithTrees } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PinButton } from "../../components/PinButton";
import { useSending } from "../../hooks/useSending";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { surfaceMutedHoverBg } from "../../theme/classes";
import {
  linkText,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ASK_LINK_WORDS } from "../ask-body/ask-body-words";
import { ThreadCard } from "../margin/ThreadCard";
import type { CommentActionFailure } from "../margin/useCommentActionQueue";
import type { Thread as CommentThread, ThreadComment } from "../margin/useMarginItems";
import { type AgentPart, AgentParts, type AgentText, useAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import {
  linkMarkOf,
  linkWordsAt,
  type MarkdownRendering,
  renderWithEngine,
} from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { documentItemPath, nodeRouteFromHref } from "../refs/routes";
import type { DwellRef } from "../shell/useDwell";
import { quoteInto } from "../threads/quote-reply";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { Avatar } from "./Avatar";
import { agentThreadOf, type BeginReply, type ReplyTarget, replyTargets } from "./composer-model";
import {
  type CommentDeliveryAttempt,
  type Conversation,
  commentDeliveries,
  latestAttempts,
  targetHasPost,
} from "./conversation-model";
import { DeliveryRecipient } from "./DeliveryRecipient";
import {
  duplicateText,
  endedByDeleteText,
  failedSendWords,
  failureGuidance,
  keptForRole,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  withdrawnText,
  withGuidance,
} from "./delivery";
import { ReplyButton } from "./ReplyButton";
import { TurnActions } from "./ReplyTurn";
import type { SaveCommentEdit } from "./send-request";
import { capabilitiesForTarget, ResendModes, takesMode } from "./TargetedMessageCard";
import { useTabAgents, useUnread } from "./tab-values";
import { phoneThreadComposerKey, threadReplySendKey } from "./usePhoneThread";

function targetPart(target: string | null, storedTitles?: ReadonlyMap<string, string>): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined
    ? target
    : { sessionId, storedTitle: storedTitles?.get(sessionId) };
}

const CORNER_MARK = "absolute -top-2 right-2 z-[1]";

export function UnreadMark({ at, corner = false }: { at: string; corner?: boolean }): ReactNode {
  const unread = useUnread(at);
  if (!unread) return null;
  const mark = (
    <span
      className={`inline-flex h-5 shrink-0 items-center self-center rounded-full px-2 text-xs leading-none font-semibold ${surfaceMutedBg} ${linkText}`}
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
  actions,
  author,
  children,
  current,
  id,
  register,
  under,
}: {
  actions: ReactNode;
  author: Actor;
  children: ReactNode;
  current: boolean;
  id: string;
  register?: DwellRef;
  under?: ReactNode;
}): ReactNode {
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`group mt-2 rounded-lg px-2 py-1 ${surfaceMutedHoverBg}`}
      data-turn={id}
      ref={register}
    >
      <div className="flex gap-3">
        <Avatar actor={author} />
        <div className="min-w-0 flex-1">{children}</div>
        <TurnActions>{actions}</TurnActions>
      </div>
      {under}
    </li>
  );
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
  text: Pick<AgentText, "sessionShown">,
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
          : text.sessionShown(
              sessionId,
              author.kind === "session" && author.id === sessionId
                ? author.origin?.session_title
                : undefined
            ),
    };
  });
  return { ...base, mentions };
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
  replies,
  retrying,
}: {
  comment: Pick<CommentWithTrees, "body" | "body_tree" | "id">;
  deleted: PostDeletion | null;
  deliveries: readonly CommentDeliveryAttempt[];
  onRetry: (delivery: CommentDeliveryAttempt, recipient: AgentPart) => void;
  replies: readonly CommentWithTrees[];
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
  const latest = latestAttempts(deliveries);
  return (
    <ul
      aria-label="Mention deliveries"
      className={`mt-2 space-y-1 text-xs [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}
    >
      {deliveries.map((delivery) => {
        const capabilities = capabilitiesForTarget(delivery.target, agents);
        const actionable =
          offered &&
          latest.get(delivery.target) === delivery.attempt &&
          !targetHasPost(comment, delivery, replies);
        const canRetry = takesMode(capabilities, delivery.delivery);
        const guidance = actionable ? failureGuidance(delivery) : undefined;
        const recipient = targetPart(delivery.target, mentionTitles);
        const ended = delivery.state === "failed" && delivery.error === DELETED_POST_DELIVERY_ERROR;
        const withdrawn = delivery.withdrawn_at != null;
        const failure =
          delivery.error === null || ended ? undefined : failedSendWords(delivery.error, delivery);
        return (
          <li
            className="flex flex-wrap items-center gap-x-2"
            key={`${delivery.target}:${delivery.attempt}`}
          >
            <span>
              <DeliveryRecipient reached={delivery.session_id} recipient={recipient} /> ·{" "}
              {withdrawn ? (
                withdrawnText
              ) : delivery.state === "queued" ? (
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
            {!canRetry || !actionable || (delivery.state !== "failed" && !withdrawn) ? null : (
              <button
                className={`min-h-8 font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText}`}
                {...heldPress(retrying, () => onRetry(delivery, recipient))}
                type="button"
              >
                {retrying ? "Retrying…" : "Retry"}
              </button>
            )}
            {!actionable ? null : (
              <ResendModes
                capabilities={capabilities}
                onRetry={(mode) => onRetry({ ...delivery, delivery: mode }, recipient)}
                retrying={retrying}
                state={delivery.state}
                targetName={recipient}
                used={delivery.delivery}
                variant="link"
                withdrawn={withdrawn}
              />
            )}
            {canRetry || (actionable && delivery.state === "sent" && !withdrawn) ? null : (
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
  const retryGuard = useSubmitGuard();
  const retry = useKeyedWrite({
    label: ({ delivery, recipient }: { delivery: CommentDeliveryAttempt; recipient: AgentPart }) =>
      `Delivery of the comment to ${agentText.part(recipient)} again, as ${MODE_LABELS[delivery.delivery]}`,
    onMutate: pressOfWrite,
    onSettled: () => retryGuard.release(),
    onSuccess: (_attempt, _delivery, press: WritePress) =>
      holdThroughRead(invalidateWaitingForPaused(queryClient, commentsKey), press),
    method: "POST",
    write: ({ delivery }, bounds) =>
      api.createCommentDelivery(delivery.comment_id, delivery.target, delivery.delivery, bounds),
  });
  const thread: CommentThread = {
    anchor: item.root.anchor,
    key: item.root.id,
    lastReplyAt: item.replies.at(-1)?.created_at,
    replies: [...item.replies],
    resolved: item.closed,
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
              onRetry={(delivery, recipient) =>
                retryGuard.guard(() => retry.mutate({ delivery, recipient }))
              }
              replies={item.replies}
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
      <div className="flex justify-end gap-1">
        {forceExpanded ? null : (
          <button
            aria-expanded={currentExpanded}
            className={`min-h-8 font-medium disabled:cursor-not-allowed disabled:opacity-50 ${linkText}`}
            disabled={currentExpanded && replySending}
            onClick={toggleThread}
            type="button"
          >
            {currentExpanded ? "Collapse thread" : "Expand thread"}
          </button>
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
