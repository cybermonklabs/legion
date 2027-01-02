import type { Actor } from "@legion/contracts";
import { Button, ChipText, TextButton } from "@legion/design/ui";
import { hashKey, type MutationKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefCallback, useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { focusOwnStop, ownStopOf, useFocusLossOwner } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { PagePalette } from "../../components/tooltips";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { stopUnlessPressed, useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useSending } from "../../hooks/useSending";
import {
  inlineWarningText,
  quoteAccentBorder,
  quoteBodyText,
  selectedCardBg,
  selectedCardBorder,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  pressClearance,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { CommentDeliveryList, type MentionRetry } from "../conversation/CommentDeliveryList";
import { commentReplyMentions } from "../conversation/composer-draft";
import { agentThreadOf, replyTargets } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { DECIDED_REPLY_WORDS } from "../conversation/composer-words";
import type { CommentDeliveryAttempt } from "../conversation/delivery";
import { useHeldSend, useHeldSends, useHeldSendsUnder } from "../conversation/held-sends";
import { KeptReplyOffer, KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { KeptReply } from "../conversation/KeptReply";
import { MentionComposer } from "../conversation/MentionComposer";
import { ReplyButton } from "../conversation/ReplyButton";
import { passageItem, ReplyQuote } from "../conversation/ReplyQuote";
import type { SaveCommentEdit } from "../conversation/send-request";
import { useUnsentDrafts } from "../conversation/unsent-drafts";
import { AgentName, useCachedAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { PostBody, PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildProjectPath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { issueArtifactItemPath, itemRoute, type PagedReferenceRoute } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { sameDisplayTree } from "../refs/tree-fragment";
import { quoteInto, useQuoteTarget } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { threadLayout } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { useMarkThreadRead } from "../threads/useMarkThreadRead";
import { marginReplySendKey, useMargin } from "./margin-context";
import { SuggestionDiff } from "./SuggestionDiff";
import { SuggestionDocumentLink, SuggestionSentence } from "./SuggestionSentence";
import {
  type CommentActionFailure,
  type PendingAction,
  useOfferedActions,
} from "./useCommentActionQueue";
import {
  composerOwner,
  type MarginItemAction,
  type MarginOwner,
  type Thread,
  type ThreadComment,
} from "./useMarginItems";
import type { MarginReply } from "./useMarginReply";

const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

const NO_REPLY_SEND: MutationKey = ["thread-card", "no-reply-composer"];

export interface ThreadDeliveries {
  readonly hasPost: (comment: ThreadComment, attempt: CommentDeliveryAttempt) => boolean;
  readonly of: (commentId: string) => readonly CommentDeliveryAttempt[];
  readonly retry: MentionRetry;
}

export interface ThreadCardProps {
  actionFailure: CommentActionFailure | undefined;
  artifactSlug: string | undefined;
  className?: string;
  currentReplyId?: string;
  composerClassName?: string;
  deliveries?: ThreadDeliveries;
  hideReplyComposer?: boolean;
  expanded: boolean;
  hovered: boolean;
  isClosed: boolean;
  onAction(id: string, action: MarginItemAction): void;
  onEdit: SaveCommentEdit;
  onRetryAction(): void;
  onSelect?(): void;
  onOpenReply?(): void;
  onToggle(): void;
  onQuoteReply?: ((blocks: readonly string[]) => void) | null;
  replyToReply?: {
    readonly disabled: boolean;
    readonly press: (reply: ThreadComment) => void;
    readonly quote: (reply: ThreadComment, blocks: readonly string[]) => void;
  };
  owner: MarginOwner;
  pendingAction: PendingAction | undefined;
  reopenControl?: string;
  reply?: MarginReply;
  replyBoxRef?: RefCallback<HTMLElement>;
  replyMutationKey?: MutationKey;
  showDocumentLink?: boolean;
  showReference?: boolean;
  pulseOrphanBlock?: boolean;
  selected?: boolean;
  thread: Thread;
  viewerLogin: string;
  editingCommentId: string | undefined;
  savingCommentEditId: string | undefined;
  onEditingChange(id: string | undefined): void;
}

function DeliveriesOf({
  comment,
  deliveries,
}: {
  comment: ThreadComment;
  deliveries: ThreadDeliveries | undefined;
}): ReactNode {
  const attempts = deliveries?.of(comment.id) ?? [];
  return deliveries === undefined || attempts.length === 0 ? null : (
    <CommentDeliveryList
      comment={comment}
      deleted={postDeletion(comment)}
      deliveries={attempts}
      hasPost={(attempt) => deliveries.hasPost(comment, attempt)}
      onRetry={deliveries.retry.press}
      retrying={deliveries.retry.retrying}
    />
  );
}

function CollapsedRootPreview({
  className = "",
  comment,
  deleted,
  elementTiming,
  lines,
  onTextPaint,
}: {
  className?: string;
  comment: ThreadComment;
  deleted: PostDeletion | null;
  elementTiming?: string;
  lines: 1 | 2;
  onTextPaint: (hasWords: boolean) => void;
}): ReactNode {
  return (
    <span className={`flex min-w-0 items-baseline gap-1 ${className}`}>
      <PostPreview
        taskComments={WHOLE_TEXT}
        className="min-w-0 flex-1"
        deleted={deleted}
        elementTiming={elementTiming}
        lines={lines}
        onTextPaint={onTextPaint}
        markdown={comment.body}
        source={textSourceOf(
          "comment",
          comment.id,
          comment.issue_key,
          comment.question_document,
          comment.author.kind
        )}
        surface="margin-thread-preview"
        tree={comment.body_tree}
        wholeText
      />
      <EditedMark
        at={comment.edited_at}
        className={`shrink-0 text-xs ${textMutedOnSurfaceMuted}`}
        deleted={deleted}
      />
    </span>
  );
}

function CommentBody({
  artifactSlug,
  children,
  comment,
  elementTiming,
  owner,
  showOrphan,
  showReference,
}: {
  artifactSlug: string | undefined;
  children?: ReactNode;
  comment: ThreadComment;
  elementTiming?: string;
  owner: MarginOwner;
  showOrphan: boolean;
  showReference: boolean;
}): ReactNode {
  const anchor = comment.anchor;
  const deleted = postDeletion(comment);
  const suggestion = comment.suggestion;
  const reference = itemRoute("comment", comment, owner.kind === "document" ? owner : undefined);
  const source = textSourceOf(
    "comment",
    comment.id,
    comment.issue_key,
    comment.question_document,
    comment.author.kind
  );
  let orphanNotice: ReactNode = null;
  if (showOrphan && anchor?.orphaned) {
    const item = { id: comment.id, kind: "comment" } as const;
    const originalPath =
      comment.issue_key === null
        ? owner.kind === "document"
          ? buildProjectPath({
              item,
              kind: "document",
              project: owner.project,
              slug: owner.slug,
              version: anchor.version,
            })
          : undefined
        : artifactSlug === undefined
          ? undefined
          : issueArtifactItemPath(comment.issue_key, artifactSlug, anchor.version, item);
    orphanNotice =
      originalPath === undefined ? null : (
        <p className={`mb-2 text-xs font-medium ${inlineWarningText}`}>
          Text changed.{" "}
          <Link className="underline" to={originalPath}>
            View original text
          </Link>
        </p>
      );
  }
  return (
    <>
      {anchor === null || suggestion !== null ? null : (
        <blockquote className={`mb-2 border-l-2 pl-2 ${quoteAccentBorder} ${quoteBodyText}`}>
          {}
          {anchor.quote}
        </blockquote>
      )}
      {orphanNotice}
      {suggestion === null ? (
        <PostBody
          taskComments={WHOLE_TEXT}
          deleted={deleted}
          markdown={comment.body}
          source={source}
          surface="margin-comment-body"
          tree={comment.body_tree}
          wholeText
        />
      ) : null}
      {suggestion !== null && anchor !== null ? (
        <div className="space-y-1 font-mono text-xs">
          {children ?? (
            <SuggestionDiff clamp={false} quote={anchor.quote} suggestion={suggestion} />
          )}
          {comment.body === "Suggested replacement." ? null : (
            <div className={`font-sans ${textSecondaryOnSurface}`}>
              <PostBody
                taskComments={WHOLE_TEXT}
                deleted={deleted}
                markdown={comment.body}
                source={source}
                surface="margin-comment-body"
                tree={comment.body_tree}
                wholeText
              />
            </div>
          )}
        </div>
      ) : null}
      <CommentByline
        comment={comment}
        deleted={deleted}
        elementTiming={elementTiming}
        reference={showReference ? reference : undefined}
      />
    </>
  );
}

function CommentByline({
  above = false,
  comment,
  deleted,
  edited = true,
  elementTiming,
  name,
  reference,
  staticActor = false,
}: {
  above?: boolean;
  comment: ThreadComment;
  deleted: PostDeletion | null;
  edited?: boolean;
  elementTiming?: string;
  name?: string;
  reference?: PagedReferenceRoute;
  staticActor?: boolean;
}): ReactNode {
  return (
    <p
      className={`${above ? "mb-2" : "mt-2"} flex flex-wrap items-center gap-x-1 text-xs ${textMutedOnSurfaceMuted}`}
    >
      {}
      <span key={elementTiming ?? ""} {...{ elementtiming: elementTiming }}>
        {name ?? (
          <AgentName actor={comment.author} inline kind={staticActor ? "static" : undefined} />
        )}{" "}
        · <Timestamp at={comment.created_at} />
        {edited ? <EditedMark at={comment.edited_at} deleted={deleted} /> : null}
      </span>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
    </p>
  );
}

function DeletedCommentEdit({ commentId }: { commentId: string }): ReactNode {
  const mutationKey = [...COMMENT_EDIT_SEND_KEY, commentId];
  const store = useHeldSends();
  const held = useHeldSend(mutationKey);
  const unsent = useUnsentDrafts();
  const { copy, status } = useCopyFeedback();
  const name = composerNameOf(mutationKey);
  const kept = unsent
    .useAway(name)
    .find((away) => away.replyTo === null && away.anchor === undefined);
  const refused = held?.status === "refused" ? held : undefined;
  const draft = refused?.draft.draft ?? (held === undefined ? kept?.draft : undefined);
  if (draft === undefined) return null;
  return (
    <div className="mt-2 space-y-2">
      <div className={`space-y-1 text-sm ${textMutedOnSurfaceMuted}`} role="status">
        <p>
          This comment was deleted, and Dispatch saves no edit of a deleted comment. Your unsaved
          edit is kept in this browser.
        </p>
        {status === "copied" ? <p>Your edit is copied.</p> : null}
        {typeof status === "object" ? (
          <p className={dangerText}>
            Your edit was not copied: this browser refused the clipboard. It is still kept here.
          </p>
        ) : null}
      </div>
      <div className="flex flex-wrap gap-3 xl:any-pointer-coarse:gap-y-6 xl:any-pointer-coarse:pb-3">
        <Button onClick={() => copy(draft.body)} variant="link">
          Copy my edit
        </Button>
        <Button
          onClick={() => {
            if (refused !== undefined) store.discard(mutationKey);
            else unsent.forgetAway(name, { anchor: undefined, replyTo: null });
          }}
          variant="link-danger"
        >
          Discard my edit
        </Button>
      </div>
    </div>
  );
}

function KeptReplyToDecided({
  accepted,
  actor,
  mutationKey,
}: {
  accepted: boolean;
  actor: Actor;
  mutationKey: MutationKey;
}): ReactNode {
  return (
    <KeptReplyOffer mutationKey={mutationKey}>
      {DECIDED_REPLY_WORDS.before}
      <AgentName actor={actor} inline />
      {DECIDED_REPLY_WORDS.answered}
      {DECIDED_REPLY_WORDS.decided[accepted ? "accepted" : "rejected"]}
      {DECIDED_REPLY_WORDS.kept}
    </KeptReplyOffer>
  );
}

function OtherKeptReply({
  decided,
  onOpen,
  post,
}: {
  readonly decided: { readonly accepted: boolean; readonly actor: Actor } | undefined;
  readonly onOpen: (id: string) => void;
  readonly post: ThreadComment;
}): ReactNode {
  const key = marginReplySendKey(post.id);
  const held = useHeldSend(key);
  const kept = useUnsentDrafts().useKept(composerNameOf(key));
  if (held?.status !== "refused" && !kept) return null;
  if (postDeletion(post) !== null) {
    return <KeptReplyToDeleted actor={post.author} mutationKey={key} parentKind="comment" />;
  }
  if (decided !== undefined && held?.status !== "refused") {
    return <KeptReplyToDecided {...decided} mutationKey={key} />;
  }
  return (
    <div className="mt-2 flex flex-wrap items-center gap-3">
      <p className={`text-sm ${textMutedOnSurfaceMuted}`} role="status">
        <KeptReply actor={post.author} press="Continue reply" />
      </p>
      <Button onClick={() => onOpen(post.id)} variant="link">
        Continue reply
      </Button>
    </div>
  );
}

export function ThreadCard({
  actionFailure,
  artifactSlug,
  className,
  currentReplyId,
  composerClassName,
  deliveries,
  hideReplyComposer = false,
  expanded,
  hovered,
  isClosed,
  onAction,
  onEdit,
  onOpenReply,
  onRetryAction,
  onSelect,
  onToggle,
  onQuoteReply,
  replyToReply,
  owner,
  selected = false,
  showDocumentLink = true,
  showReference = true,
  pendingAction,
  pulseOrphanBlock = true,
  reopenControl,
  reply,
  replyBoxRef,
  replyMutationKey: callerReplyKey,
  thread,
  viewerLogin,
  editingCommentId: editingId,
  savingCommentEditId,
  onEditingChange: setEditingId,
}: ThreadCardProps): ReactNode {
  const { focusBlock } = useMargin();
  const active = expanded || selected;
  const root = thread.root.comment;
  const rootDeleted = postDeletion(root);
  const rootSuggestion = root.suggestion;
  const { elementtiming } = useTurnFirstScreen();
  const [wordlessProse, setWordlessProse] = useState<{
    body: string;
    tree: ThreadComment["body_tree"];
  }>();
  const proseIsWordless =
    wordlessProse?.body === root.body && sameDisplayTree(wordlessProse.tree, root.body_tree);
  const onTextPaint = (hasWords: boolean) => {
    if (hasWords) {
      if (wordlessProse !== undefined) setWordlessProse(undefined);
    } else if (!proseIsWordless) {
      setWordlessProse({ body: root.body, tree: root.body_tree });
    }
  };
  const showProsePreview =
    rootSuggestion === null ||
    rootDeleted !== null ||
    (root.body !== "Suggested replacement." && root.body.trim() !== "");
  const proseHasWords = showProsePreview && (rootDeleted !== null || !proseIsWordless);
  const terminalSuggestion = rootSuggestion !== null && rootSuggestion.accepted !== null;
  const pending = pendingAction !== undefined;
  const offer = useOfferedActions(root, actionFailure, pendingAction, !isClosed);
  const offered = offer.actions;
  const sentenceId = useId();
  const sentence =
    rootSuggestion === null || offer.sentence === undefined ? null : (
      <SuggestionSentence
        firstText={!expanded && !proseHasWords}
        id={sentenceId}
        sentence={offer.sentence}
        suggestion={rootSuggestion}
      />
    );
  const showSuggestionDiff =
    rootSuggestion !== null &&
    (sentence !== null ||
      (proseHasWords
        ? root.anchor !== null
        : Boolean(root.anchor?.quote.trim() || rootSuggestion.replace_with.trim())));
  const foldedWords = proseHasWords || showSuggestionDiff;
  const documentLink =
    showDocumentLink && offer.acceptInDocument ? (
      <SuggestionDocumentLink comment={root} owner={owner} />
    ) : null;
  const resolutionLabel =
    rootSuggestion?.accepted === true
      ? "Accepted"
      : rootSuggestion?.accepted === false
        ? "Rejected"
        : "Resolved";
  const decisionRead = useQuery({
    enabled: expanded && terminalSuggestion && rootDeleted === null && !pending,
    queryKey:
      owner.kind === "issue"
        ? ["comments", owner.key, "suggestion-decision", root.id]
        : ["artifact", owner.artifactId, "comments", "suggestion-decision", root.id],
    queryFn: async ({ signal }) =>
      (await api.get("/api/v2/comments/{id}", { id: root.id }, undefined, { signal, trees: false }))
        .suggestion_decision ?? null,
    staleTime: (query) => (query.state.data ? "static" : 0),
  });
  const decision = decisionRead.data;
  const resolutionIsDecision =
    decision != null &&
    decision.at === root.resolved_at &&
    decision.actor.kind === root.resolved_by?.kind &&
    decision.actor.id === root.resolved_by?.id;
  const newestReply = thread.replies.at(-1);
  const markRead = useMarkThreadRead({
    enabled: expanded,
    newestShownAt: newestReply?.created_at,
    owner: owner.kind === "issue" ? { issue: owner.key } : { artifact: owner.artifactId },
    threadId: root.id,
  }).ref;
  const [threadOrder] = useThreadOrder();
  const { composerFirst, shown } = threadLayout({
    collapse: false,
    order: threadOrder,
    replies: thread.replies,
  });
  const threadItems = [root, ...thread.replies];
  const heldEdits = useHeldSendsUnder(COMMENT_EDIT_SEND_KEY);
  const editing = (comment: ThreadComment) =>
    postDeletion(comment) === null &&
    (editingId === comment.id || heldEdits.some((held) => held.request.edit?.id === comment.id));
  const editorClosed = useRef(false);
  const editorLeft = useFocusHandOff((left) => {
    const card = articleRef.current;
    if (card === null) return undefined;
    const edit = card.querySelector<HTMLElement>(
      `[data-comment-edit="${left.dataset.commentEditor}"]`
    );
    if (edit !== null) return edit;
    return ownStopOf(card);
  }, editorClosed);
  const renderEditor = (comment: ThreadComment) => (
    <div className="contents" data-comment-editor={comment.id} ref={editorLeft}>
      <MentionComposer
        box="margin-comment-edit"
        edit={{ body: comment.body, id: comment.id }}
        kind="comment"
        mutationKey={[...COMMENT_EDIT_SEND_KEY, comment.id]}
        onClose={(byReader) => {
          editorClosed.current = byReader;
          setEditingId(undefined);
        }}
        onSent={() => setEditingId(undefined)}
        owner={composerOwner(owner)}
        saveEdit={onEdit}
      />
    </div>
  );
  const editButton = (comment: ThreadComment) =>
    savingCommentEditId === undefined &&
    !isClosed &&
    postDeletion(comment) === null &&
    comment.author.kind === "user" &&
    comment.author.id === viewerLogin ? (
      <Button
        data-comment-edit={comment.id}
        onClick={() => setEditingId(comment.id)}
        variant="link"
      >
        Edit
      </Button>
    ) : null;
  const authorText = useCachedAgentText();
  const replyParent = reply?.post ?? root;
  const replyAuthor = replyParent.author;
  const party = agentThreadOf(root, [root, ...thread.replies]);
  const carriedMentions =
    party !== undefined || reply?.mentions === undefined
      ? []
      : commentReplyMentions(
          replyAuthor,
          replyTargets({ mentions: reply.mentions }, root),
          authorText.author
        );
  const replyMentions = carriedMentions.length === 0 ? undefined : carriedMentions;
  const replyMutationKey = reply?.mutationKey ?? callerReplyKey;
  const replyOpen = reply?.isOpen ?? true;
  const replyDeleted = postDeletion(replyParent);
  const takesReply = rootDeleted === null || replyDeleted === null;
  const heldReply = useHeldSend(replyMutationKey);
  const unsentReply = useUnsentDrafts().useKept(
    (expanded && replyOpen) || replyMutationKey === undefined ? "" : hashKey(replyMutationKey)
  );
  const decided =
    rootDeleted === null && rootSuggestion !== null && rootSuggestion.accepted !== null
      ? { accepted: rootSuggestion.accepted, actor: root.author }
      : undefined;
  const decidedWithNoSend =
    decided !== undefined && (heldReply === undefined || replyDeleted !== null);
  const showsReplyComposer = expanded && replyOpen && replyDeleted === null && !decidedWithNoSend;
  const focusTaken = showsReplyComposer ? reply?.focusTaken : undefined;
  useEffect(() => focusTaken?.(), [focusTaken]);
  const canOpenReply =
    (!replyOpen || (onOpenReply !== undefined && decided === undefined)) &&
    takesReply &&
    !decidedWithNoSend;
  const replyClosed = useRef(false);
  const expandButton = useRef<HTMLButtonElement>(null);
  const replyLeft = useFocusHandOff(() => expandButton.current, replyClosed);
  const cardUnlessPressed = (left: HTMLElement) => stopUnlessPressed(left, articleRef.current);
  const replyTaken = useFocusHandOff((left) => {
    const formerParentId = left.getAttribute("data-thread-reply-editor");
    const replaced = showsReplyComposer && formerParentId !== replyParent.id;
    if (!replaced && expandButton.current === null) return cardUnlessPressed(left);
    const former = [root, ...thread.replies].find((post) => post.id === formerParentId);
    return postDeletion(former) === null ? undefined : cardUnlessPressed(left);
  });
  const failureLeft = useFocusHandOff(cardUnlessPressed);
  const acceptLeft = useFocusHandOff(cardUnlessPressed);
  const decisions = useRef<HTMLSpanElement>(null);
  useFocusLossOwner(decisions, () => {
    const card = articleRef.current;
    if (card === null) return false;
    focusOwnStop(card);
    return document.activeElement === card;
  });
  const closeReply = (byReader: boolean) => {
    replyClosed.current = byReader;
    onToggle();
  };
  const replyBox = showsReplyComposer ? (
    <div
      className="contents"
      data-thread-reply-editor={replyParent.id}
      key={replyParent.id}
      ref={replyTaken}
    >
      <div className="contents" hidden={hideReplyComposer} ref={replyLeft}>
        <MentionComposer
          box="margin-thread-reply"
          closed={isClosed}
          finishing={terminalSuggestion}
          focusOnReply={reply === undefined || reply.focusTaken !== undefined}
          frame={composerClassName}
          inline
          key={`${replyParent.id}:${replyMentions !== undefined}`}
          kind="comment"
          mutationKey={replyMutationKey}
          onCancelReply={() => closeReply(true)}
          onClose={closeReply}
          onSent={() => {}}
          owner={composerOwner(owner)}
          replyParent={replyParent}
          replyTo={{
            actor: replyAuthor,
            excerpt: "",
            id: replyParent.id,
            parentKind: "comment",
            thread: party,
            questionDocument: replyParent.question_document,
            mentions: replyMentions,
          }}
        />
      </div>
    </div>
  ) : null;
  const replyComposer =
    replyBox === null ? null : (
      <div className="contents" ref={replyBoxRef}>
        {replyBox}
      </div>
    );
  const keptReply =
    replyDeleted === null &&
    (!expanded || !replyOpen) &&
    !decidedWithNoSend &&
    (heldReply?.status === "refused" || unsentReply) ? (
      <div className="mt-2 flex flex-wrap items-center gap-3">
        <p className={`text-sm ${textMutedOnSurfaceMuted}`} role="status">
          <KeptReply actor={replyParent.author} press={reopenControl ?? "Reply"} />
        </p>
        {!expanded && reopenControl === undefined ? (
          <Button onClick={onToggle} variant="link">
            Reply
          </Button>
        ) : null}
      </div>
    ) : null;
  const keptReplyToDeleted =
    replyDeleted === null || replyMutationKey === undefined ? null : (
      <KeptReplyToDeleted
        actor={replyParent.author}
        mutationKey={replyMutationKey}
        parentKind="comment"
      />
    );
  const keptReplyToDecided =
    !decidedWithNoSend || replyDeleted !== null || replyMutationKey === undefined ? null : (
      <KeptReplyToDecided {...decided} mutationKey={replyMutationKey} />
    );
  const otherKeptReply = (post: ThreadComment) =>
    reply === undefined || post.id === replyParent.id ? null : (
      <OtherKeptReply decided={decided} onOpen={reply.open} post={post} />
    );
  const roomBelow =
    keptReply === null ? "xl:any-pointer-coarse:not-last:pb-1" : "xl:any-pointer-coarse:pb-3";
  const articleRef = useRef<HTMLElement>(null);
  const { sending: replySending } = useSending(replyMutationKey ?? NO_REPLY_SEND);
  useQuoteTarget(
    articleRef,
    terminalSuggestion || !takesReply || replySending || onQuoteReply === null
      ? null
      : onQuoteReply !== undefined
        ? { quote: onQuoteReply }
        : replyMutationKey === undefined
          ? null
          : {
              quote: (blocks) => {
                if (!expanded || !replyOpen) onToggle();
                quoteInto(replyMutationKey, blocks);
              },
            }
  );
  const decisionFailed = offer.failure?.kind === "accept" || offer.failure?.kind === "reject";
  const failureUnderWords =
    decisionFailed &&
    (expanded
      ? sentence !== null || (!editing(root) && rootSuggestion !== null && root.anchor !== null)
      : showSuggestionDiff);
  const failureLine =
    offer.failure === undefined ? null : (
      <div className="my-2 font-sans last:mb-0" ref={failureLeft}>
        <QueryError
          message={offer.failure.message}
          onRetry={offer.failure.retryable ? onRetryAction : undefined}
          retryRef={failureLeft}
          retrying={pending}
        />
      </div>
    );

  return (
    <>
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: the card exposes its expand/collapse state to the margin bridge */}
      <article
        aria-current={active ? "true" : undefined}
        aria-busy={pending || undefined}
        aria-expanded={expanded}
        className={`rounded-lg border p-3 text-sm shadow-sm ${
          active || hovered ? `${selectedCardBorder} ${selectedCardBg}` : card
        } ${className ?? ""}`}
        data-hovered={hovered ? "true" : undefined}
        data-anchor-block={thread.anchor?.block_id ?? undefined}
        ref={articleRef}
        onClickCapture={() => {
          if (
            pulseOrphanBlock &&
            thread.anchor?.orphaned &&
            typeof thread.anchor.block_id === "string"
          ) {
            focusBlock(thread.anchor.block_id);
          }
        }}
        onKeyDown={(event) => {
          if (
            event.target !== event.currentTarget ||
            (event.key !== "Enter" && event.key !== " ")
          ) {
            return;
          }
          event.preventDefault();
          onSelect?.();
        }}
        onClick={(event) => {
          if (
            event.target instanceof Element &&
            event.target.closest("a, button, input, label, select, textarea") !== null
          ) {
            return;
          }
          if (
            pulseOrphanBlock &&
            thread.anchor?.orphaned &&
            typeof thread.anchor.block_id === "string"
          ) {
            focusBlock(thread.anchor.block_id);
          }
          event.stopPropagation();
          onSelect?.();
        }}
        data-margin-item={thread.key}
        data-issue-comment-result={root.issue_key === null ? undefined : root.id}
        data-testid={`margin-comment-${thread.key}`}
      >
        {rootSuggestion === null ? null : (
          <header className="mb-2 flex flex-wrap items-center justify-between gap-2">
            <PagePalette>
              <ChipText label="Suggestion" tone="label" />
            </PagePalette>
            {offered.includes("reject") ? (
              <span className="flex items-center gap-2" ref={decisions}>
                {offered.includes("accept") ? (
                  <Button
                    aria-describedby={sentence === null ? undefined : sentenceId}
                    aria-label="Accept suggestion"
                    onClick={(event) => {
                      armHeldClick(event);
                      onAction(root.id, "accept");
                    }}
                    pending={pending}
                    ref={acceptLeft}
                    variant="success-outline"
                  >
                    Accept
                  </Button>
                ) : null}
                <Button
                  aria-label="Reject suggestion"
                  onClick={(event) => {
                    armHeldClick(event);
                    onAction(root.id, "reject");
                  }}
                  pending={pending}
                  variant="danger-outline"
                >
                  Reject
                </Button>
              </span>
            ) : null}
          </header>
        )}
        {decisionFailed && !failureUnderWords ? failureLine : null}
        {expanded ? (
          <>
            {editing(root) ? (
              <>
                {sentence === null ? null : <div className="mb-2">{sentence}</div>}
                {failureUnderWords ? failureLine : null}
                {elementtiming === undefined ? null : (
                  <CommentByline
                    comment={root}
                    deleted={rootDeleted}
                    elementTiming={elementtiming}
                  />
                )}
                {renderEditor(root)}
              </>
            ) : (
              <>
                <CommentBody
                  artifactSlug={artifactSlug}
                  comment={root}
                  elementTiming={elementtiming}
                  owner={owner}
                  showOrphan
                  showReference={showReference}
                >
                  {sentence ??
                    (rootSuggestion === null ? null : (
                      <SuggestionDiff
                        clamp={false}
                        quote={root.anchor?.quote}
                        suggestion={rootSuggestion}
                      />
                    ))}
                  {failureUnderWords ? failureLine : null}
                </CommentBody>
                {rootDeleted === null ? null : <DeletedCommentEdit commentId={root.id} />}
                <DeliveriesOf comment={root} deliveries={deliveries} />
              </>
            )}
            {otherKeptReply(root)}
            {isClosed && !canOpenReply ? null : (
              <div
                className={`mt-2 flex flex-wrap items-center gap-3 text-sm xl:any-pointer-coarse:has-[button]:mt-3 ${pressClearance}`}
              >
                {offered.includes("reopen") ? (
                  <Button
                    key="reopen"
                    onClick={(event) => {
                      armHeldClick(event);
                      onAction(root.id, "reopen");
                    }}
                    pending={pending}
                    variant="link"
                  >
                    Reopen
                  </Button>
                ) : offered.includes("resolve") ? (
                  <Button
                    key="resolve"
                    onClick={(event) => {
                      armHeldClick(event);
                      onAction(root.id, "resolve");
                    }}
                    pending={pending}
                    variant="link"
                  >
                    Resolve
                  </Button>
                ) : null}
                {isClosed ? null : editButton(root)}
                {canOpenReply ? (
                  <Button
                    data-thread-reply=""
                    onClick={onOpenReply ?? onToggle}
                    ref={expandButton}
                    variant="link"
                  >
                    Reply
                  </Button>
                ) : null}
                {!isClosed && pending ? (
                  <span className={`text-xs ${textMutedOnSurfaceMuted}`} role="status">
                    Saving…
                  </span>
                ) : null}
                {documentLink}
              </div>
            )}
            {decisionFailed ? null : failureLine}
            {terminalSuggestion ? (
              <p className={`mt-2 text-xs xl:any-pointer-coarse:mt-3 ${textMutedOnSurfaceMuted}`}>
                {resolutionLabel}
                {decision == null ? null : (
                  <>
                    {" "}
                    by <AgentName actor={decision.actor} inline /> · <Timestamp at={decision.at} />
                  </>
                )}
              </p>
            ) : null}
            {root.resolved &&
            (!terminalSuggestion || !decisionRead.isPending) &&
            !resolutionIsDecision &&
            root.resolved_by !== null &&
            root.resolved_at !== null ? (
              <p className={`mt-2 text-xs xl:any-pointer-coarse:mt-3 ${textMutedOnSurfaceMuted}`}>
                Resolved by <AgentName actor={root.resolved_by} inline /> ·{" "}
                <Timestamp at={root.resolved_at} />
              </p>
            ) : null}
            {composerFirst ? replyComposer : null}
            {shown.length === 0 ? null : (
              <ol aria-label="Replies" className={`mt-3 space-y-2 border-t pt-3 ${borderDefault}`}>
                {shown.map((reply) => {
                  const quoted =
                    reply.reply_block == null
                      ? undefined
                      : passageItem(reply.reply_block, threadItems);
                  const row = (
                    <>
                      {reply.reply_block == null ? null : (
                        <ReplyQuote
                          author={quoted?.author}
                          block={reply.reply_block}
                          className="mb-2"
                          deleted={postDeletion(quoted)}
                          edited={quoted?.edited_at}
                          excerpt=""
                          source={textSourceOf(
                            "comment",
                            quoted?.id,
                            quoted?.issue_key,
                            quoted?.question_document,
                            quoted?.author.kind
                          )}
                        />
                      )}
                      <CommentBody
                        artifactSlug={artifactSlug}
                        comment={reply}
                        owner={owner}
                        showOrphan={false}
                        showReference={showReference || replyToReply !== undefined}
                      />
                      {postDeletion(reply) === null ? null : (
                        <DeletedCommentEdit commentId={reply.id} />
                      )}
                      <DeliveriesOf comment={reply} deliveries={deliveries} />
                      {otherKeptReply(reply)}
                      <div className="mt-2 flex gap-3 text-sm xl:any-pointer-coarse:has-[button]:mt-3">
                        {editButton(reply)}
                        {replyToReply === undefined || postDeletion(reply) !== null ? null : (
                          <ReplyButton
                            comment={reply.id}
                            disabled={replyToReply.disabled}
                            onClick={() => replyToReply.press(reply)}
                          />
                        )}
                      </div>
                    </>
                  );
                  return (
                    <li
                      aria-current={reply.id === currentReplyId ? "true" : undefined}
                      className={`rounded-lg p-2 ${card}`}
                      data-reply=""
                      data-issue-comment-result={reply.issue_key === null ? undefined : reply.id}
                      key={reply.id}
                      ref={reply === newestReply ? markRead : undefined}
                      style={{ marginLeft: "0px" }}
                    >
                      {editing(reply) ? (
                        <>
                          {renderEditor(reply)}
                          {otherKeptReply(reply)}
                        </>
                      ) : replyToReply === undefined ? (
                        row
                      ) : (
                        <QuotableText
                          onQuote={
                            replyToReply.disabled || postDeletion(reply) !== null
                              ? undefined
                              : (blocks) => replyToReply.quote(reply, blocks)
                          }
                        >
                          {row}
                        </QuotableText>
                      )}
                    </li>
                  );
                })}
              </ol>
            )}
          </>
        ) : (
          <div className={`flex ${textPrimaryOnSurface} ${roomBelow}`}>
            <TextButton
              aria-expanded={false}
              onClick={(event) => {
                if (event.target instanceof Element && event.target.closest("a") !== null) return;
                if (
                  pulseOrphanBlock &&
                  thread.anchor?.orphaned &&
                  typeof thread.anchor.block_id === "string"
                ) {
                  focusBlock(thread.anchor.block_id);
                }
                onToggle();
              }}
              ref={expandButton}
              tone="inherit"
              wrap
            >
              {}
              <span className="block">
                <CommentByline
                  above
                  comment={root}
                  deleted={rootDeleted}
                  edited={!showProsePreview}
                  elementTiming={foldedWords ? undefined : elementtiming}
                  name={
                    foldedWords && root.author.kind === "session"
                      ? authorText.byline(root.author)
                      : undefined
                  }
                  staticActor
                />
                {showSuggestionDiff ? (
                  <>
                    {root.anchor?.orphaned ? (
                      <p className={`mb-2 text-xs font-medium ${inlineWarningText}`}>
                        Text changed.
                      </p>
                    ) : null}
                    <span className="block space-y-1 font-mono text-xs">
                      {sentence ?? (
                        <SuggestionDiff
                          clamp
                          firstText={!proseHasWords}
                          quote={root.anchor?.quote}
                          suggestion={rootSuggestion}
                        />
                      )}
                    </span>
                  </>
                ) : root.anchor === null ? null : (
                  <blockquote
                    className={`mb-2 border-l-2 pl-2 ${quoteAccentBorder} ${quoteBodyText}`}
                  >
                    {}
                    {root.anchor.quote}
                  </blockquote>
                )}
                {showProsePreview ? (
                  <CollapsedRootPreview
                    className={
                      showSuggestionDiff ? `mt-2 text-xs ${textSecondaryOnSurface}` : undefined
                    }
                    comment={root}
                    deleted={rootDeleted}
                    elementTiming={elementtiming}
                    lines={showSuggestionDiff ? 1 : 2}
                    onTextPaint={onTextPaint}
                  />
                ) : null}
                {thread.replies.length === 0 ? null : (
                  <p className={`mt-2 text-xs ${textMutedOnSurfaceMuted}`}>
                    {thread.replies.length} {thread.replies.length === 1 ? "reply" : "replies"} ·
                    last reply{" "}
                    {thread.lastReplyAt === undefined ? null : (
                      <Timestamp at={thread.lastReplyAt} />
                    )}
                  </p>
                )}
              </span>
            </TextButton>
          </div>
        )}
        {expanded || !failureUnderWords ? null : failureLine}
        {expanded || documentLink === null ? null : (
          <p className="mt-2 empty:hidden">{documentLink}</p>
        )}
        {keptReply}
        {keptReplyToDeleted}
        {keptReplyToDecided}
        {composerFirst ? null : replyComposer}
        {expanded ? null : <DeliveriesOf comment={root} deliveries={deliveries} />}
        {expanded || decisionFailed ? null : failureLine}
      </article>
    </>
  );
}
