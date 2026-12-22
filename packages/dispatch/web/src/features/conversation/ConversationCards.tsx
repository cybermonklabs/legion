import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import { MENTION_SIGN } from "@legion/contracts/dispatch-mention-sign";
import { isMentionWords } from "@legion/contracts/dispatch-mentions";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { readAfterOwnEdit } from "../../api/corrected-post";
import type { Actor, Artifact, CommentWithTrees } from "../../api/types";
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
import type { Thread as CommentThread } from "../margin/useMarginItems";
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
import { agentThreadOf, type ReplyTarget } from "./composer-model";
import {
  type CommentDeliveryAttempt,
  type Conversation,
  commentDeliveries,
} from "./conversation-model";
import {
  duplicateText,
  endedByDeleteText,
  failureGuidance,
  isSafeRetry,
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
import { capabilitiesForTarget } from "./TargetedMessageCard";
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

/** Quote reply on a message's words (`threads/quote-reply.ts`): the docked composer answers
 *  `target`, and the words' Markdown blocks go at the end of what it holds. */
export type QuoteReply = (target: ReplyTarget, blocks: readonly string[]) => void;

export function TurnPin({ onPin, pinned }: { onPin: () => void; pinned: boolean }): ReactNode {
  return <PinButton label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} quiet />;
}

/** A card drawn beside its author's avatar, a handoff's: the avatar, the card's text
 *  (`children`) and its controls (`actions`) in one row, and what the card draws under that row
 *  (`under`). */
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

/** What the composer quotes when the reader replies to `comment`, the root of its thread: its
 *  author, and either the one mention of an agent thread's root, which the reply mentions beside
 *  its draft (`agentThreadOf`), or the mentions any other reply starts with, each named as the
 *  mention picker names it (`sessionText`). */
function commentReplyTarget(
  comment: CommentWithTrees,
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
    to: buildIssuePath({ id: comment.id, key: issueKey, kind: "comment" }),
  };
  const thread = agentThreadOf(comment);
  if (thread !== undefined) return { ...base, thread };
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
  return { ...base, mentions };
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
 *  for it, and, on the latest attempt to its target where that attempt failed or a stop withdrew
 *  it, the send in each other mode the target takes, as the targeted-message card offered it
 *  (`DeliveryRetry`): a new attempt under a key of its own, so it carries no safe-retry promise.
 *  While a retry's write is out (`retrying`), every button of the list is held (`heldPress`), not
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
  const latest = new Map<string, number>();
  for (const delivery of deliveries) {
    latest.set(delivery.target, Math.max(latest.get(delivery.target) ?? 0, delivery.attempt));
  }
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
        const withdrawn = delivery.withdrawn_at != null;
        const otherModes =
          offered &&
          !ended &&
          latest.get(delivery.target) === delivery.attempt &&
          (withdrawn || delivery.state === "failed")
            ? (["btw", "steer"] as const).filter(
                (mode) =>
                  mode !== delivery.delivery &&
                  (capabilities === undefined || capabilities.includes(mode))
              )
            : [];
        return (
          <li
            className="flex flex-wrap items-center gap-x-2"
            key={`${delivery.target}:${delivery.attempt}`}
          >
            <span>
              <AgentParts parts={[recipient]} /> ·{" "}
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
              {delivery.error === null || ended
                ? ""
                : ` · ${guidance === undefined ? delivery.error : withGuidance(delivery.error, guidance)}`}
              {delivery.error === null && guidance !== undefined ? ` · ${guidance}` : ""}
            </span>
            {!canRetry || !safeRetry ? null : (
              <button
                className={`min-h-8 font-medium ${linkText}`}
                {...heldPress(retrying, () => onRetry(delivery, recipient))}
                type="button"
              >
                Retry
              </button>
            )}
            {otherModes.map((mode) => (
              <button
                className={`min-h-8 font-medium ${linkText}`}
                key={mode}
                {...heldPress(retrying, () => onRetry({ ...delivery, delivery: mode }, recipient))}
                type="button"
              >
                Use {MODE_LABELS[mode]} instead
              </button>
            ))}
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
