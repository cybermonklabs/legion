import { Button, CardHeader } from "@legion/design";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import type { Actor, Artifact, CommentWithTrees, MessageDeliveryMode } from "../../api/types";
import { PinButton } from "../../components/PinButton";
import { useSending } from "../../hooks/useSending";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { deliveryAttempts } from "../agents/attempts";
import { conversationItemId } from "../issue/pins";
import { ThreadCard } from "../margin/ThreadCard";
import type { CommentActionFailure } from "../margin/useCommentActionQueue";
import type { Thread as CommentThread } from "../margin/useMarginItems";
import { type AgentText, useAgentPerson, useAgentText } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { PostBody } from "../refs/PostBody";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { POST_MARK_WORDS, postDeletion } from "../refs/post-marks";
import { relativeTimeLabel } from "../refs/relative-time";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  documentItemPath,
} from "../refs/routes";
import { useRelativeTimeTick } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { Avatar } from "./Avatar";
import {
  ConversationThread,
  type ConversationThreadData,
  type QuoteReply,
  recipientOf,
  replyTargetFor,
  targetPart,
} from "./ConversationThreads";
import type { ReplyTarget } from "./composer-model";
import {
  type CommentDeliveryAttempt,
  type Conversation,
  commentDeliveries,
  type MessageConversation,
} from "./conversation-model";
import { MODE_LABELS } from "./delivery";
import { ReplyButton } from "./ReplyButton";
import { TurnActions } from "./ReplyTurn";
import type { SaveCommentEdit } from "./send-request";
import { TargetedMessageCard } from "./TargetedMessageCard";
import { capabilitiesForTarget } from "./TargetedMessageDelivery";
import { useTabAgents, useUnread } from "./tab-values";
import { phoneThreadComposerKey, threadReplySendKey } from "./usePhoneThread";

/** Paint the corner badge after the positioned card, but below the docked composer's layer. */
const CORNER_MARK = "absolute -top-2 right-2";

/** A reply's activity can mark its root unread without changing the root's stored timestamp. */
export function UnreadMark({ at, corner = false }: { at: string; corner?: boolean }): ReactNode {
  const unread = useUnread(at);
  if (!unread) return null;
  const mark = (
    <span className="inline-flex h-[var(--size-slot)] shrink-0 items-center self-center rounded-full bg-surface-hover px-2 type-meta text-accent">
      New
    </span>
  );
  return corner ? <div className={CORNER_MARK}>{mark}</div> : mark;
}

export function TurnPin({ onPin, pinned }: { onPin: () => void; pinned: boolean }): ReactNode {
  return <PinButton label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} quiet />;
}

interface TurnActionsData {
  readonly reference?: DispatchReferenceRoute;
  readonly reply?: {
    readonly disabled: boolean;
    readonly target: ReplyTarget;
    readonly onReply: (target: ReplyTarget) => void;
  };
  readonly pin: { readonly onPin: () => void; readonly pinned: boolean };
}

/** A card drawn beside its author's avatar, a message's or a handoff's: the avatar, the card's
 *  text (`children`) and its controls (`actions`) in one row, and what the card draws under that
 *  row (`under`, a message's thread). */
export function AvatarTurn({
  actions,
  author,
  children,
  current,
  id,
  register,
  under,
}: {
  actions: TurnActionsData;
  author: Actor;
  children: ReactNode;
  current: boolean;
  /** The card's `data-turn`. */
  id: string;
  register?: DwellRef;
  under?: ConversationThreadData;
}): ReactNode {
  return (
    <li
      aria-current={current ? "true" : undefined}
      className="group mt-2 rounded-card px-2 py-1 hover:bg-surface-hover"
      data-turn={id}
      ref={register}
    >
      <div className="flex gap-3">
        <Avatar actor={author} />
        <div className="min-w-0 flex-1">{children}</div>
        <TurnActions>
          {actions.reference === undefined ? null : <CopyRefButton route={actions.reference} />}
          {actions.reply === undefined ? null : (
            <ReplyButton
              disabled={actions.reply.disabled}
              onClick={() => {
                if (actions.reply !== undefined) actions.reply.onReply(actions.reply.target);
              }}
            />
          )}
          <TurnPin {...actions.pin} />
        </TurnActions>
      </div>
      {under === undefined ? null : <ConversationThread {...under} />}
    </li>
  );
}

export function MessageByline({
  reference,
  item,
}: {
  reference?: DispatchReferenceRoute;
  item: MessageConversation;
}): ReactNode {
  const message = item.root;
  const author = useAgentPerson(message.author);
  const unread = useUnread(item.at);
  useRelativeTimeTick();
  const createdAt = new Date(message.created_at);
  return (
    <>
      <CardHeader
        who={{ author, avatar: false }}
        time={{
          relative: relativeTimeLabel(createdAt, Date.now()) ?? message.created_at,
          full: createdAt.toLocaleString(),
          dateTime: message.created_at,
        }}
        status={{
          record: unread ? { word: "New", tone: "progress" } : undefined,
          wording:
            postDeletion(message) === null && message.edited_at != null
              ? { word: `· ${POST_MARK_WORDS.edited}` }
              : undefined,
        }}
        actions={
          reference === undefined
            ? undefined
            : [
                {
                  kind: "copy",
                  id: "copy-ref",
                  value: buildDispatchReference(reference),
                  what: "reference",
                  dataAttributes: { "data-copy-ref": "" },
                },
              ]
        }
      />
    </>
  );
}

/** A message's text and quote target, shared by ordinary and targeted message turns. Each kind
 *  is a row of the reading list, which a mount names in its own `surface` as written, so each
 *  kind has its mount. */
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
  const source = textSourceOf("message", item.root.id, issueKey);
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
          deleted={deleted}
          markdown={item.root.body}
          source={source}
          surface="conversation-message"
          tree={item.root.body_tree}
        />
      ) : (
        <PostBody
          deleted={deleted}
          markdown={item.root.body}
          source={source}
          surface="conversation-targeted-message"
          tree={item.root.body_tree}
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
  /** Quote reply on the message's words, in a reply to it; absent while no reply can start. */
  onQuoteReply: QuoteReply | undefined;
  onReply: (target: ReplyTarget) => void;
  pinned: boolean;
  register?: DwellRef;
  replyDisabled: boolean;
}): ReactNode {
  return (
    <AvatarTurn
      actions={{
        reference: { id: item.root.id, key: issueKey, kind: "message" },
        reply:
          postDeletion(item.root) === null
            ? {
                disabled: replyDisabled,
                onReply,
                target: replyTargetFor(item.root, item, issueKey),
              }
            : undefined,
        pin: { onPin, pinned },
      }}
      author={item.root.author}
      current={current}
      id={item.id}
      register={register}
      under={{ currentReplyId, issueKey, onQuoteReply, onReply, replyDisabled, root: item }}
    >
      <MessageByline item={item} />
      <MessageTurnText issueKey={issueKey} item={item} onQuoteReply={onQuoteReply} />
    </AvatarTurn>
  );
}

/** What the composer quotes when the reader replies to `comment`: its author, and the
 *  mentions the reply starts with, each named as the mention picker names it (`sessionText`). */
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
    to: buildIssuePath({ id: comment.id, key: issueKey, kind: "comment" }),
  };
}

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
  issueArtifacts: ReadonlyMap<string, Artifact>;
  composerClassName?: string;
  current: boolean;
  /** The reply a deep link named, marked inside the thread. */
  currentReplyId: string | undefined;
  /** The comment whose editor is open in the thread. The tab owns it, so the phone thread view's
   *  card, drawn afresh each time the view opens, finds the editor the reader left open. */
  editingCommentId: string | undefined;
  /** Whether the reader has the thread open inline. The tab owns it, so a comment whose thread is
   *  open stays in the list whoever resolves it (`shown`), with its reply and the reply's send. */
  expanded: boolean;
  forceExpanded?: boolean;
  hideReplyComposer?: boolean;
  /** Drops the card's `New` mark. The phone thread dialog sets it: the reader has the
   *  conversation open and is reading it, so the badge says nothing above the card they are in,
   *  and a card that never draws one cannot move the thread's rows when it goes. The mark is
   *  written from that same card a second after it is on screen, and the `lastReadSeq` it moves
   *  is in the `unreadBoundary` read's key, so the read re-enters `isPending`, `unreadFrom` goes
   *  undefined and every `New` unmounts - under whatever the reader is pressing in the thread. */
  hideUnreadMark?: boolean;
  isClosed: boolean;
  isPhone?: boolean;
  issueKey: string;
  item: Extract<Conversation, { kind: "comment" }>;
  onAction: (id: string, kind: "accept" | "reject" | "resolve" | "reopen") => void;
  onEditingChange: (id: string | undefined) => void;
  onPhoneThreadToggle?: () => void;
  onPin: () => void;
  /** Starts a reply, and says whether it did: a send that is out refuses it. On a phone a comment's
   *  reply is its thread's, so the host opens the thread with it. */
  onReply: (target: ReplyTarget) => boolean;
  onRetryAction: () => void;
  pendingAction: boolean;
  pinned: boolean;
  register?: DwellRef;
  replyDisabled: boolean;
  /** The tab's send name, beneath which the thread card's own reply composer names its send
   *  (`threadReplySendKey`). */
  sendKey: MutationKey;
  setExpanded: (expanded: boolean) => void;
  viewerLogin: string;
}): ReactNode {
  const queryClient = useQueryClient();
  const agentText = useAgentText();
  const [savingCommentEditId, setSavingCommentEditId] = useState<string>();
  /** One attempt of a comment edit's save, which marks the comment saving while it is out and
   *  reads the issue's comments again once it lands (`readAfterOwnEdit`): `save` is the request
   *  the composer's press made (`SaveCommentEdit`). */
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
  // Collapse thread waits for the reply until its deadline, so its answer lands where it was sent;
  // past it the reader may leave, and the held-send store keeps the reply for the thread's return.
  const { sending: replySending, sendingNow: replySendingNow } = useSending(replySendKey, {
    untilDeadline: true,
  });
  const retryGuard = useSubmitGuard();
  const retry = useKeyedWrite({
    label: (delivery: CommentDeliveryAttempt) =>
      `Delivery of the comment to ${agentText.part(targetPart(delivery.target))} again, as ${MODE_LABELS[delivery.delivery]}`,
    onSettled: () => retryGuard.release(),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] }),
    method: "POST",
    write: (delivery, bounds) =>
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
  const deliveriesByComment = useMemo(
    () =>
      new Map(
        [item.root, ...item.replies].map((comment) => [
          comment.id,
          commentDeliveries(comment.deliveries ?? []),
        ])
      ),
    [item.root, item.replies]
  );
  const anchorArtifact =
    item.root.anchor === null ? undefined : issueArtifacts.get(item.root.anchor.artifact_id);
  const artifactSlug = anchorArtifact?.slug;
  const currentExpanded = forceExpanded || expanded;
  const toggleThread = () => {
    // A thread whose own reply is out stays open, from Send's own task on, until the send's
    // deadline (`replySendingNow`'s `untilDeadline`).
    if (currentExpanded && replySendingNow()) return;
    if (forceExpanded || (isPhone && !expanded)) {
      onPhoneThreadToggle?.();
      return;
    }
    setExpanded(!expanded);
  };
  // Quote reply on the thread's words goes where a reply to it goes: the composer already
  // answering it (the docked one), on a phone the thread's own composer, which its Reply opens,
  // and otherwise the card's reply box, opened. None while a send of the tab's is out, the
  // card's own reply among them (`replyDisabled`).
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
        // A reply the card keeps while its thread is closed comes back with Expand thread: the
        // turn's Reply answers through another composer.
        reopenControl="Expand thread"
        replyMutationKey={replySendKey}
        showReference={false}
        deliveries={{
          byComment: deliveriesByComment,
          onRetry: (delivery) => retryGuard.guard(() => retry.mutate(delivery)),
          retrying: retry.isPending,
        }}
        thread={thread}
        viewerLogin={viewerLogin}
      />
      {hideUnreadMark ? null : <UnreadMark at={item.at} corner />}
      {item.root.anchor === null || anchorArtifact === undefined ? null : (
        <Link
          className="ml-3 type-body text-accent"
          to={documentItemPath(anchorArtifact, { id: item.root.id, kind: "comment" })}
        >
          View in document
        </Link>
      )}
      <div className="flex justify-end gap-1">
        {forceExpanded ? null : (
          <Button
            aria-expanded={currentExpanded}
            variant="ghost"
            disabled={currentExpanded && replySending}
            onClick={toggleThread}
            type="button"
          >
            {currentExpanded ? "Collapse thread" : "Expand thread"}
          </Button>
        )}
        <CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "comment" }} />
        {postDeletion(item.root) === null ? (
          <ReplyButton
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
  /** Quote reply on the message's words, in a reply to it; absent while no reply can start. */
  onQuoteReply: QuoteReply | undefined;
  onReply: (target: ReplyTarget) => void;
  register?: DwellRef;
  replyDisabled: boolean;
}): ReactNode {
  // The card judges its delivery's capabilities itself, so it is one of the few drawn again when
  // the agent list's read settles (`useTabAgents`).
  const agents = useTabAgents();
  const queryClient = useQueryClient();
  const text = useAgentText();
  const targetName = recipientOf(item.root.deliveries ?? [], item.root.target);
  const retry = useKeyedWrite({
    label: (delivery: MessageDeliveryMode) =>
      `Delivery to ${text.part(targetName)} again, as ${MODE_LABELS[delivery]}`,
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ["issue-messages", issueKey] }),
    method: "POST",
    write: (delivery, bounds) => api.createMessageDelivery(item.root.id, delivery, bounds),
  });
  const capabilities = capabilitiesForTarget(item.root.target, agents);
  const asker = item.root.author;

  return (
    <TargetedMessageCard
      answeredBy={item.answer?.author}
      canAside={capabilities?.includes("aside") !== false}
      canBtw={capabilities?.includes("btw") !== false}
      canSteer={capabilities?.includes("steer") !== false}
      current={current}
      deleted={postDeletion(item.root)}
      deliveries={deliveryAttempts(item.root.deliveries ?? [], targetName, item.root.target)}
      avatar={asker}
      onReply={() => onReply(replyTargetFor(item.root, item, issueKey))}
      onRetry={retry.mutate}
      register={register}
      replyDisabled={replyDisabled}
      retrying={retry.isPending}
      targetName={targetName}
      thread={{
        kind: "conversation",
        currentReplyId,
        issueKey,
        onQuoteReply,
        onReply,
        replyDisabled,
        root: item,
      }}
      turnID={item.id}
    >
      <MessageByline reference={{ id: item.root.id, key: issueKey, kind: "message" }} item={item} />
      <MessageTurnText issueKey={issueKey} item={item} onQuoteReply={onQuoteReply} />
    </TargetedMessageCard>
  );
}
