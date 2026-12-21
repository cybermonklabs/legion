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
import type {
  Actor,
  Artifact,
  CommentWithTrees,
  MessageDelivery,
  MessageDeliveryMode,
  MessageWithTrees,
} from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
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
import { Timestamp } from "../refs/Timestamp";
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
import {
  deliveryMode,
  duplicateText,
  endedByDeleteText,
  failureGuidance,
  isSafeRetry,
  keptForRole,
  MODE_LABELS,
  queuedAttemptParts,
  resendable,
  withGuidance,
} from "./delivery";
import { ReplyButton } from "./ReplyButton";
import { ReplyTurn, ThreadReplies, TurnActions } from "./ReplyTurn";
import type { SaveCommentEdit } from "./send-request";
import { capabilitiesForTarget, TargetedMessageCard } from "./TargetedMessageCard";
import { useTabAgents, useUnread } from "./tab-values";
import { phoneThreadComposerKey, threadReplySendKey } from "./usePhoneThread";

/** A delivery's address as `AgentParts` draws it: a `session:` address is that session, drawn
 *  by `AgentName`, with the comment's stored mention title as its fallback; a role stays text. */
function targetPart(target: string | null, storedTitles?: ReadonlyMap<string, string>): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined
    ? target
    : { sessionId, storedTitle: storedTitles?.get(sessionId) };
}

/** The session a thread's newest attempt reached, or the target it was aimed at: what the card
 *  and its delivery lines call the recipient. */
function recipientOf(deliveries: readonly MessageDelivery[], target: string | null): AgentPart {
  const last = deliveries.at(-1);
  return last === undefined || last.session_id === ""
    ? targetPart(target)
    : { sessionId: last.session_id, storedTitle: undefined };
}

/** The Retry of a targeted message's delivery, the root's or a reply's (`messageId`): it sends the
 *  delivery to `targetName` again in the mode pressed, and keeps the press that began it live
 *  until the read of the issue's messages that its answer asks for has answered (`useReadBound`),
 *  so the pressed Retry, held while that read is out (`heldPress`), hands its focus on when the
 *  read takes it away. Its label names `targetName` by `text`, the caller's agent text bound to
 *  the message the recipient comes from (`useAgentText`). */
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

/**
 * Where the mark goes on a card that draws no metadata line to carry it: over the card's
 * top-right corner, out of the flow, as an ask's own urgency notch hangs over its top-left
 * (`AskCard`). The read mark clears about a second after the card is on screen, and a mark
 * with a block of its own would drop every card under it by that block's height as it went,
 * under a finger already reaching for one. The 8 px lift leaves the mark's lower half inside
 * the card's own top padding, so it covers no text, and `z-[1]` paints it over a card that is
 * positioned itself (`AskCard` again) while staying under the docked composer's `z-[8]`, which
 * the list scrolls behind on a phone.
 */
const CORNER_MARK = "absolute -top-2 right-2 z-[1]";

/** The mark an unread conversation carries: its newest activity, `at`, is at or after the
 *  reader's watermark (`user_issue_state.last_read_seq`, as the tab's unread boundary: `useUnread`,
 *  `tab-values.ts`). It is exactly as tall as the `text-sm` line it sits in (`h-5`, that line's
 *  20 px box) and centred in it rather than aligned on its own baseline, which in an
 *  `items-baseline` byline would push the pill down and grow the row by a pixel. So a byline
 *  holding the mark is already the height it will be once the read mark clears it a second later,
 *  and no card moves under a reader's finger. `corner` hangs it over the card's corner
 *  (`CORNER_MARK`). */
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
      actions={<CopyRefButton route={{ id: reply.id, key: issueKey, kind: "message" }} />}
      at={reply.created_at}
      author={reply.author}
      body={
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
            source={textSourceOf("message", reply.id, issueKey)}
            surface="conversation-reply"
            tree={reply.body_tree}
            wholeText
          />
        </QuotableText>
      }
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
        source: textSourceOf("message", parent?.id, issueKey),
        to:
          reply.in_reply_to === null
            ? undefined
            : buildIssuePath({ id: reply.in_reply_to, key: issueKey, kind: "message" }),
      }}
      replyDisabled={replyDisabled}
      turnID={conversationItemId("message", reply.id)}
    />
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

export function TurnPin({ onPin, pinned }: { onPin: () => void; pinned: boolean }): ReactNode {
  return <PinButton label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} quiet />;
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
  actions: ReactNode;
  author: Actor;
  children: ReactNode;
  current: boolean;
  /** The card's `data-turn`. */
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

/** A message's byline, as both message cards draw it: its author, when it was sent and whether it
 *  was edited since, what the card puts beside them (`actions`), and its `New` mark. `layout` is
 *  the line's own flex layout, which each card sets. */
function MessageByline({
  actions,
  item,
  layout,
}: {
  actions?: ReactNode;
  item: MessageConversation;
  layout: string;
}): ReactNode {
  const message = item.root;
  const firstScreen = useTurnFirstScreen();
  return (
    <p className={`${layout} text-sm ${textSecondaryOnSurface}`}>
      <AgentName actor={message.author} className="font-semibold" inline />
      {/* A flex item, so the box that holds the time's text: the first card's mark. */}
      <span {...firstScreen}>
        <Timestamp at={message.created_at} />
        <EditedMark at={message.edited_at} deleted={postDeletion(message)} />
      </span>
      {actions}
      <UnreadMark at={item.at} />
    </p>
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
  /** Quote reply on the message's words, in a reply to it; absent while no reply can start. */
  onQuoteReply: QuoteReply | undefined;
  onReply: (target: ReplyTarget) => void;
  pinned: boolean;
  register?: DwellRef;
  replyDisabled: boolean;
}): ReactNode {
  return (
    <AvatarTurn
      actions={
        <>
          <CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "message" }} />
          {postDeletion(item.root) === null ? (
            <ReplyButton
              disabled={replyDisabled}
              onClick={() => onReply(replyTargetFor(item.root, item, issueKey))}
            />
          ) : null}
          <TurnPin onPin={onPin} pinned={pinned} />
        </>
      }
      author={item.root.author}
      current={current}
      id={item.id}
      register={register}
      under={
        <Thread
          currentReplyId={currentReplyId}
          issueKey={issueKey}
          onQuoteReply={onQuoteReply}
          onReply={onReply}
          replyDisabled={replyDisabled}
          root={item}
        />
      }
    >
      <MessageByline item={item} layout="flex items-baseline gap-2" />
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

/** The titles the stored text put in session mentions. Read the same grouped link words and
 *  formatting as the renderer, not Markdown syntax or a cached registry title. A link's text
 *  nodes occupy `words.length` document positions, so the next part of that link is not read
 *  again as a new mention where its author formatted only part of its words. */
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

/** A comment's mention deliveries, at least one, each with its Retry while `isSafeRetry` holds
 *  for it. While a retry's write is out (`retrying`), every Retry of the list is held
 *  (`heldPress`), as the targeted-message card's retry row is held (`DeliveryRetry`), not
 *  disabled. The pressed one keeps the focus and its Tab stop, and a press of any of them sends
 *  nothing. */
function CommentDeliveryList({
  comment,
  deleted,
  deliveries,
  onRetry,
  retrying,
}: {
  comment: Pick<CommentWithTrees, "body" | "body_tree">;
  /** The comment's deletion, where its author deleted it (`postDeletion`): a deleted comment's
   *  mention is sent again in no mode (`resendable`). */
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
  // Asked once for the comment: every attempt of a deleted comment offers no Retry and earns none
  // of the guidance that names one, so the attempt its delete ended reads the delete's words alone.
  const offered = resendable(deleted);
  return (
    <ul
      aria-label="Mention deliveries"
      className={`mt-2 space-y-1 text-xs ${textSecondaryOnSurface}`}
    >
      {deliveries.map((delivery) => {
        const capabilities = capabilitiesForTarget(delivery.target, agents);
        const outcome = {
          state: delivery.state,
          createdAt: delivery.created_at,
          duplicate: delivery.duplicate,
          answeredWithError: delivery.answeredWithError,
          error: delivery.error,
        };
        // The same rule the targeted-message card applies: a mention's Retry re-sends its own
        // mode under its own key, so it is offered only while `isSafeRetry` holds, and the
        // guidance beside it names that Retry or a new comment, both of which a closed issue
        // takes too.
        const safeRetry = offered && isSafeRetry(outcome);
        const canRetry = capabilities === undefined || capabilities.includes(delivery.delivery);
        const guidance = offered ? failureGuidance(outcome, "mention") : undefined;
        const recipient = targetPart(delivery.target, mentionTitles);
        // A send the post's delete ended did not fail: the delete ended it. Its line says so where
        // the state stands, in the words the targeted message card says it in, as the Pinned and
        // Activity tabs say it, and says nothing after them.
        const ended = delivery.state === "failed" && delivery.error === DELETED_POST_DELIVERY_ERROR;
        return (
          <li
            className="flex flex-wrap items-center gap-x-2"
            key={`${delivery.target}:${delivery.attempt}`}
          >
            <span>
              <AgentParts parts={[recipient]} /> ·{" "}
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
              {delivery.error === null || ended
                ? ""
                : ` · ${guidance === undefined ? delivery.error : withGuidance(delivery.error, guidance)}`}
              {delivery.error === null && guidance !== undefined ? ` · ${guidance}` : ""}
            </span>
            {!canRetry || !safeRetry ? null : (
              <button
                className={`min-h-8 font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText}`}
                {...heldPress(retrying, () => onRetry(delivery, recipient))}
                type="button"
              >
                {retrying ? "Retrying…" : "Retry"}
              </button>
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

/** What a comment's card reads of a document of its issue: the document's id, which the comment's
 *  anchor names, and where the document stands, which the card's link to it is built from
 *  (`documentItemPath`). A new version of the document moves none of it. */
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
  const agentText = useAgentText(item);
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
    resolved: item.closed,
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
        // A reply the card keeps while its thread is closed comes back with Expand thread: the
        // turn's Reply answers through another composer.
        reopenControl="Expand thread"
        replyMutationKey={replySendKey}
        showReference={false}
        // A comment with no deliveries draws no list, so its card does not follow the agent rows
        // the list judges each delivery's capabilities by (`useTabAgents`).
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
  const text = useAgentText(item.root);
  const targetName = recipientOf(item.root.deliveries ?? [], item.root.target);
  const retry = useDeliveryRetry(issueKey, item.root.id, targetName, text);
  const asker = item.root.author;

  return (
    <TargetedMessageCard
      answeredBy={item.answer?.author}
      body={
        <>
          <MessageByline
            actions={<CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "message" }} />}
            item={item}
            layout="flex flex-wrap items-center gap-x-2"
          />
          <MessageTurnText issueKey={issueKey} item={item} onQuoteReply={onQuoteReply} />
        </>
      }
      capabilities={{ tabTarget: item.root.target }}
      current={current}
      deleted={postDeletion(item.root)}
      deliveries={deliveryAttempts(item.root.deliveries ?? [], targetName, item.root.target)}
      header={<Avatar actor={asker} />}
      onReply={() => onReply(replyTargetFor(item.root, item, issueKey))}
      onRetry={retry.mutate}
      register={register}
      replyDisabled={replyDisabled}
      retrying={retry.isPending}
      targetName={targetName}
      thread={
        <Thread
          currentReplyId={currentReplyId}
          issueKey={issueKey}
          onQuoteReply={onQuoteReply}
          onReply={onReply}
          replyDisabled={replyDisabled}
          root={item}
        />
      }
      turnID={item.id}
    />
  );
}
