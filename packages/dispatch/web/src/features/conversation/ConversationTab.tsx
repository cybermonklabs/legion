import { DELETED_POST_DELIVERY_ERROR } from "@legion/contracts/dispatch-api-constants";
import {
  type MutationKey,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { api, issueStateRequest, type WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type {
  Actor,
  Artifact,
  CommentWithTrees,
  MessageDelivery,
  MessageDeliveryMode,
  MessageWithTrees,
  UserState,
} from "../../api/types";
import { heldPress } from "../../components/held-press";
import { PinButton } from "../../components/PinButton";
import { FOOT_COMPOSER_FRAME_BOUND, useFootInset } from "../../hooks/useFootInset";
import { useSending } from "../../hooks/useSending";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { compareTimestamps } from "../../lib/timestamps";
import {
  surfaceMutedHoverBg,
  textMutedOnCanvas,
  textPrimaryOnSurface,
  textPrimaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkText,
  primaryButtonBg,
  primaryButtonHoverBg,
  secondaryButtonBorder,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { deliveryAttempts } from "../agents/attempts";
import { placeInView } from "../doc/readers-place";
import { AskCard } from "../inbox/AskCard";
import { writePin } from "../issue/pin-write";
import { conversationItemId, isPinnedConversation, stateForIssue } from "../issue/pins";
import { ThreadCard } from "../margin/ThreadCard";
import {
  type CommentAction,
  type CommentActionFailure,
  useCommentActionQueue,
} from "../margin/useCommentActionQueue";
import type { Thread as CommentThread } from "../margin/useMarginItems";
import {
  AgentName,
  type AgentPart,
  AgentParts,
  type AgentText,
  useAgentText,
} from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownBody } from "../refs/MarkdownBody";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { sessionOfAddress } from "../refs/party-mention";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { documentItemPath } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { PHONE_VIEWPORT_QUERY, useDialog, useMediaQuery } from "../shell/useDialog";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import { threadLayout } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { useMarkThreadRead } from "../threads/useMarkThreadRead";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";
import { Avatar } from "./Avatar";
import { type ReplyTarget, replyParentOf } from "./composer-model";
import {
  activityFrontier,
  conversationCommentsQuery,
  useCommentRows,
} from "./conversation-comments";
import {
  buildConversations,
  type CommentDeliveryAttempt,
  type Conversation,
  type ConversationFilter,
  commentDeliveries,
  focusConversation,
  handoffFields,
  listedReplies,
  type MessageConversation,
  matchesFilter,
  sameConversation,
} from "./conversation-model";
import {
  deliveryMode,
  duplicateText,
  endedByDeleteText,
  failureGuidance,
  isSafeRetry,
  MODE_LABELS,
  queuedParts,
  resendable,
  withGuidance,
} from "./delivery";
import {
  redirectedReplyTarget,
  useHeldReplyTo,
  useHeldSends,
  useHeldSendsUnder,
} from "./held-sends";
import { DraftOffer } from "./KeptDraftOffers";
import { GoneReply, KeptReply } from "./KeptReply";
import { MentionComposer } from "./MentionComposer";
import { FIRST_CARDS, HeldUntilNear, type NearCards, useNearCards } from "./near-cards";
import { ReplyButton } from "./ReplyButton";
import { ReplyTurn, ThreadReplies, TurnActions } from "./ReplyTurn";
import type { CarriedBlockIds } from "./send-request";
import { capabilitiesForTarget, TargetedMessageCard } from "./TargetedMessageCard";
import {
  TabAgents,
  TabValuesContext,
  useTabAgents,
  useTabValuesStore,
  useUnread,
} from "./tab-values";
import { useDrawnCount } from "./use-drawn-count";
import { useFollowLatest } from "./use-follow-latest";
import { threadRepliesSendKey, threadReplySendKey, usePhoneThread } from "./usePhoneThread";

interface ConversationTabProps {
  /** Every artifact on the issue by id - uploads and images as well as documents, which is
   *  what `IssuePage` has. A comment's anchor names one of them, and its link is built from it. */
  issueArtifacts: ReadonlyMap<string, Artifact>;
  focusItemId?: string;
  isClosed: boolean;
  issueKey: string;
  /** Called once, when the tab first places the reader at the newest card (`useFollowLatest`'s
   *  `onFirstPlacement`), before the parent's layout effects of that commit run. */
  onFirstPlacement?: () => void;
  state: UserState | undefined;
  visible: boolean;
}

const FILTERS: readonly { readonly label: string; readonly value: ConversationFilter }[] = [
  { label: "All", value: "all" },
  { label: "Open", value: "open" },
  { label: "Closed", value: "closed" },
];

/** A delivery's address as `AgentParts` draws it: a `session:` address is that session, drawn
 *  by `AgentName`; a role address stays text. */
function targetPart(target: string | null): AgentPart {
  if (target === null) return "agent";
  const sessionId = sessionOfAddress(target);
  return sessionId === undefined ? target : { sessionId, storedTitle: undefined };
}

/** The session a thread's newest attempt reached, or the target it was aimed at: what the card
 *  and its delivery lines call the recipient. */
function recipientOf(deliveries: readonly MessageDelivery[], target: string | null): AgentPart {
  const last = deliveries.at(-1);
  return last === undefined || last.session_id === ""
    ? targetPart(target)
    : { sessionId: last.session_id, storedTitle: undefined };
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
function UnreadMark({ at, corner = false }: { at: string; corner?: boolean }): ReactNode {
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

/** A reply in a thread as the Conversation renders it: the quoted parent links to that turn,
 *  a delivered reply (a human's follow-up on a targeted thread) shows its attempt and keeps the
 *  retry row while unanswered, and every reply can be replied to, on a closed issue too. */
function ConversationReply({
  currentReplyId,
  issueKey,
  markRef,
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
      actions={<CopyRefButton route={{ id: reply.id, key: issueKey, kind: "message" }} />}
      at={reply.created_at}
      author={reply.author}
      body={
        <PostBody
          deleted={postDeletion(reply)}
          markdown={reply.body}
          source={textSourceOf("message", reply.id, issueKey)}
          surface="conversation-reply"
          tree={reply.body_tree}
        />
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
    />
  );
}

function Thread({
  currentReplyId,
  issueKey,
  onReply,
  replyDisabled,
  root,
}: {
  currentReplyId: string | undefined;
  issueKey: string;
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
          onReply={onReply}
          reply={reply}
          replyDisabled={replyDisabled}
          root={root}
        />
      ))}
    </ThreadReplies>
  );
}

function TurnPin({ onPin, pinned }: { onPin: () => void; pinned: boolean }): ReactNode {
  return <PinButton label={pinned ? "Unpin" : "Pin"} onClick={onPin} pinned={pinned} quiet />;
}

/** A card drawn beside its author's avatar, a message's or a handoff's: the avatar, the card's
 *  text (`children`) and its controls (`actions`) in one row, and what the card draws under that
 *  row (`under`, a message's thread). */
function AvatarTurn({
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
  return (
    <p className={`${layout} text-sm ${textSecondaryOnSurface}`}>
      <AgentName actor={message.author} className="font-semibold" inline />
      <span>
        <Timestamp at={message.created_at} />
        <EditedMark at={message.edited_at} deleted={postDeletion(message)} />
      </span>
      {actions}
      <UnreadMark at={item.at} />
    </p>
  );
}

function MessageTurn({
  current,
  currentReplyId,

  issueKey,
  item,
  onPin,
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
          onReply={onReply}
          replyDisabled={replyDisabled}
          root={item}
        />
      }
    >
      <MessageByline item={item} layout="flex items-baseline gap-2" />
      <PostBody
        deleted={postDeletion(item.root)}
        markdown={item.root.body}
        source={textSourceOf("message", item.root.id, issueKey)}
        surface="conversation-message"
        tree={item.root.body_tree}
      />
    </AvatarTurn>
  );
}

/** How a handoff shows JSON: an array or object field. */
const handoffPre = `mt-1 max-h-64 overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

/** A handoff's body, fetched when the reader expands its card: each top-level field a labelled
 *  row, the `proof` list one row per entry. A version never changes once written, so the read
 *  is kept for the page's life. The words a session wrote - a field's string, a proof entry, or
 *  a body that is not a JSON object - are drawn by the renderer from the reading the server
 *  sends for each (`field_trees`, keyed by the text's JSON Pointer into the body, `""` for the
 *  whole of it), so a reference in them reads as its target's name and the page parses none of
 *  them. A tree is looked up among the answer's own keys alone, so no key reads a member every
 *  object inherits. A field of JSON is the session's data and is shown as the JSON it is (the
 *  reading list's `conversation-handoff-data`). */
function HandoffFields({ handoffId, id }: { handoffId: string; id: string }): ReactNode {
  const handoff = useQuery({
    queryKey: ["handoff", handoffId],
    queryFn: () => api.getHandoff(handoffId),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const fields = useMemo(
    () => (handoff.data === undefined ? undefined : handoffFields(handoff.data.body)),
    [handoff.data]
  );
  if (handoff.isPending) {
    return (
      <p className={`mt-2 text-sm ${textMutedOnSurface}`} id={id}>
        Loading handoff…
      </p>
    );
  }
  if (handoff.isError) {
    return (
      <p className={`mt-2 text-sm ${dangerText}`} id={id}>
        Could not load the handoff.
      </p>
    );
  }
  const trees = handoff.data.field_trees;
  if (fields === undefined) {
    return (
      <div className="mt-2 text-sm" data-handoff-raw id={id}>
        <MarkdownBody
          markdown={handoff.data.body}
          surface="conversation-handoff-body"
          tree={trees !== undefined && Object.hasOwn(trees, "") ? trees[""] : undefined}
        />
      </div>
    );
  }
  return (
    <dl className={`mt-2 flex flex-col gap-2 text-sm ${textPrimaryOnSurface}`} id={id}>
      {fields.map(({ field, label, path, shape, text }) => (
        <div data-handoff-field={field} key={`${field}/${label}`}>
          <dt className={`font-medium ${textMutedOnSurface}`}>{label}</dt>
          <dd className="min-w-0">
            {shape === "prose" ? (
              <MarkdownBody
                markdown={text}
                surface="conversation-handoff-body"
                tree={trees !== undefined && Object.hasOwn(trees, path) ? trees[path] : undefined}
              />
            ) : shape === "json" ? (
              // The session's data, as the JSON it is: the reading list's
              // `conversation-handoff-data`.
              <pre className={handoffPre}>{text}</pre>
            ) : (
              <span className="break-words whitespace-pre-wrap">
                {/* A number, a boolean or null, as its JSON text: the reading list's
                    `conversation-handoff-data`. */}
                {text}
              </span>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

/** One version of a phase handoff: which phase and version, the session that wrote it and when.
 *  Nobody replies to a handoff, so the card's only control besides its pin is the disclosure
 *  that reads its body. */
function HandoffTurn({
  current,
  item,
  onPin,
  pinned,
  register,
}: {
  current: boolean;
  item: Extract<Conversation, { kind: "handoff" }>;
  onPin: () => void;
  pinned: boolean;
  register?: DwellRef;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  // The card a handoff's page address names opens its fields for the reader who followed it.
  useEffect(() => {
    if (current) setExpanded(true);
  }, [current]);
  const fieldsId = useId();
  const { author, phase, version } = item.handoff;
  return (
    <AvatarTurn
      actions={<TurnPin onPin={onPin} pinned={pinned} />}
      author={author}
      current={current}
      id={item.id}
      register={register}
    >
      <p className={`flex items-baseline gap-2 text-sm ${textSecondaryOnSurface}`}>
        <AgentName actor={author} className="font-semibold" inline />
        <Timestamp at={item.handoff.created_at} />
        <UnreadMark at={item.at} />
      </p>
      <p className={`font-medium ${textPrimaryOnSurface}`}>
        {phase} handoff, version {version}
      </p>
      <button
        aria-controls={expanded ? fieldsId : undefined}
        aria-expanded={expanded}
        className={`min-h-8 text-sm font-medium ${linkText}`}
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        {expanded ? "Hide fields" : "Show fields"}
      </button>
      {expanded ? <HandoffFields handoffId={item.handoff.id} id={fieldsId} /> : null}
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

/** A comment's mention deliveries, at least one, each with its Retry while `isSafeRetry` holds
 *  for it. While a retry's write is out (`retrying`), every Retry of the list is held
 *  (`heldPress`), as the targeted-message card's retry row is held (`DeliveryRetry`), not
 *  disabled. The pressed one keeps the focus and its Tab stop, and a press of any of them sends
 *  nothing. */
function CommentDeliveryList({
  deleted,
  deliveries,
  onRetry,
  retrying,
}: {
  /** The comment's deletion, where its author deleted it (`postDeletion`): a deleted comment's
   *  mention is sent again in no mode (`resendable`). */
  deleted: PostDeletion | null;
  deliveries: readonly CommentDeliveryAttempt[];
  onRetry: (delivery: CommentDeliveryAttempt) => void;
  retrying: boolean;
}): ReactNode {
  const agents = useTabAgents();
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
        const recipient = targetPart(delivery.target);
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
                <AgentParts parts={queuedParts(recipient)} />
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
                {...heldPress(retrying, () => onRetry(delivery))}
                type="button"
              >
                Retry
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

function CommentTurn({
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
  issueArtifacts: ConversationTabProps["issueArtifacts"];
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
  /** One attempt of a comment edit's save, under the composer's key (`sendRequest`). */
  const editComment = useCallback(
    async (id: string, body: string, carried: CarriedBlockIds | undefined, bounds: WriteBounds) => {
      setSavingCommentEditId(id);
      try {
        const comment = await api.editComment(id, { body, ...carried }, bounds);
        await queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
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
        onToggle={toggleThread}
        owner={{ key: issueKey, kind: "issue" }}
        pendingAction={pendingAction}
        pulseOrphanBlock={false}
        // A reply the card keeps while its thread is closed comes back with Expand thread: the
        // turn's Reply answers through another composer.
        reopenControl="Expand thread"
        replyMutationKey={replySendKey}
        showReference={false}
        // A comment with no deliveries draws no list, so its card does not follow the agent list
        // the list judges each delivery's capabilities by (`useTabAgents`).
        renderDeliveries={(comment) => {
          const deliveries = deliveriesFor(comment.id);
          return deliveries.length === 0 ? null : (
            <CommentDeliveryList
              deleted={postDeletion(comment)}
              deliveries={deliveries}
              onRetry={(delivery) => retryGuard.guard(() => retry.mutate(delivery))}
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
          View in document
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

function TargetedMessageTurn({
  current,
  currentReplyId,
  issueKey,
  item,
  onReply,
  register,
  replyDisabled,
}: {
  current: boolean;
  currentReplyId: string | undefined;
  issueKey: string;
  item: Extract<Conversation, { kind: "targeted-message" }>;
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
      body={
        <>
          <MessageByline
            actions={<CopyRefButton route={{ id: item.root.id, key: issueKey, kind: "message" }} />}
            item={item}
            layout="flex flex-wrap items-center gap-x-2"
          />
          <PostBody
            deleted={postDeletion(item.root)}
            markdown={item.root.body}
            source={textSourceOf("message", item.root.id, issueKey)}
            surface="conversation-targeted-message"
            tree={item.root.body_tree}
          />
        </>
      }
      canAside={capabilities?.includes("aside") !== false}
      canBtw={capabilities?.includes("btw") !== false}
      canSteer={capabilities?.includes("steer") !== false}
      current={current}
      deleted={postDeletion(item.root)}
      deliveries={deliveryAttempts(item.root.deliveries ?? [], targetName)}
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
          onReply={onReply}
          replyDisabled={replyDisabled}
          root={item}
        />
      }
      turnID={item.id}
    />
  );
}

/** What a card's controls do, each the tab's own move as its latest render defines it. The tab
 *  hands every card one object that never changes (`ConversationTurn`), so a render of the tab
 *  draws no card again for a control's sake. */
interface ConversationActions {
  readonly commentAction: (id: string, kind: CommentAction) => void;
  readonly openPhoneThread: (rootId: string) => void;
  /** A comment's Reply on a phone, which answers in its thread (`usePhoneThread`'s `beginReply`). */
  readonly phoneReply: (target: ReplyTarget) => boolean;
  readonly pin: (id: string) => void;
  /** A Reply that answers in the docked composer. */
  readonly reply: (target: ReplyTarget) => boolean;
  readonly retryCommentAction: () => void;
  readonly setEditing: (rootId: string, id: string | undefined) => void;
  readonly setThreadOpen: (rootId: string, open: boolean) => void;
}

/** What every card of the tab draws from alike, memoized on its own values. Where a card's
 *  composer's draft lives - the issue, the tab's send name, the phone layout that moves a
 *  comment's reply into its thread - is handed each card on its own (`ConversationTurnProps`), so
 *  none of this decides it. Each value changes only by the reader's own act or the issue's: a
 *  send, the issue closing, its artifacts changing, another person signing in (which mounts the
 *  shell afresh). The agent list, whose read settles after the tab mounts, is no value here but
 *  the tab's store's (`tab-values.ts`), with the reader's unread boundary, so neither draws a card
 *  again. */
interface TurnShared {
  readonly actions: ConversationActions;
  /** The docked composer, or one beneath its send name, has a send out: every Reply holds. */
  readonly composerSending: boolean;
  readonly isClosed: boolean;
  readonly issueArtifacts: ConversationTabProps["issueArtifacts"];
  readonly viewerLogin: string;
}

interface ConversationTurnProps {
  readonly item: Conversation;
  readonly current: boolean;
  readonly currentReplyId: string | undefined;
  readonly isPhoneViewport: boolean;
  readonly issueKey: string;
  readonly pinned: boolean;
  /** The read mark's ref, which only the newest card carries. */
  readonly register: DwellRef | undefined;
  /** The tab's send name, beneath which a comment's card names its own reply's send. */
  readonly sendKey: MutationKey;
  readonly shared: TurnShared;
  /** A comment's own: its decision's refusal, whether the docked composer answers it, the comment
   *  whose editor is open in its thread, whether its thread is open inline and whether a decision
   *  on it is out. Every other card is handed none, so their changes draw only the comment's. */
  readonly actionFailure: CommentActionFailure | undefined;
  readonly editingCommentId: string | undefined;
  readonly expanded: boolean;
  readonly hideReplyComposer: boolean;
  readonly pendingAction: boolean;
  /** An ask's own: when the asks read last answered, which seeds its card's thread. */
  readonly asksUpdatedAt: number;
}

/** Whether a card drawn from `next` draws what one drawn from `previous` did: every prop the same
 *  value, and the conversation the same records (`sameConversation`). */
function sameTurn(previous: ConversationTurnProps, next: ConversationTurnProps): boolean {
  return (Object.keys(next) as (keyof ConversationTurnProps)[]).every((key) =>
    key === "item"
      ? sameConversation(previous.item, next.item)
      : Object.is(previous[key], next[key])
  );
}

/**
 * One card of the list, drawn again only when what it draws changes (`sameTurn`): its
 * conversation's records, its own place in the tab's state, or what every card shares. The tab
 * renders on every keystroke of the docked composer and every read that answers, the list on
 * every step of its draw (`DrawnTurns`), and the largest issue holds a thousand cards
 * (dispatch://INFRA-7630): a card drawn on each of those renders would cost the page the square
 * of the list.
 */
const ConversationTurn = memo(function ConversationTurn({
  actionFailure,
  asksUpdatedAt,
  current,
  currentReplyId,
  editingCommentId,
  expanded,
  hideReplyComposer,
  isPhoneViewport,
  issueKey,
  item,
  pendingAction,
  pinned,
  register,
  sendKey,
  shared,
}: ConversationTurnProps): ReactNode {
  const { actions, composerSending, isClosed } = shared;
  if (item.kind === "targeted-message") {
    return (
      <TargetedMessageTurn
        current={current}
        currentReplyId={currentReplyId}
        issueKey={issueKey}
        item={item}
        onReply={actions.reply}
        register={register}
        replyDisabled={composerSending}
      />
    );
  }
  if (item.kind === "message") {
    return (
      <MessageTurn
        issueKey={issueKey}
        current={current}
        currentReplyId={currentReplyId}
        item={item}
        onPin={() => actions.pin(item.id)}
        onReply={actions.reply}
        pinned={pinned}
        register={register}
        replyDisabled={composerSending}
      />
    );
  }
  if (item.kind === "handoff") {
    return (
      <HandoffTurn
        current={current}
        item={item}
        onPin={() => actions.pin(item.id)}
        pinned={pinned}
        register={register}
      />
    );
  }
  if (item.kind === "comment") {
    return (
      <CommentTurn
        actionFailure={actionFailure}
        hideReplyComposer={hideReplyComposer}
        issueArtifacts={shared.issueArtifacts}
        isPhone={isPhoneViewport}
        onPhoneThreadToggle={() => actions.openPhoneThread(item.root.id)}
        onAction={actions.commentAction}
        current={current}
        currentReplyId={currentReplyId}
        editingCommentId={editingCommentId}
        expanded={expanded}
        onEditingChange={(id) => actions.setEditing(item.root.id, id)}
        onRetryAction={actions.retryCommentAction}
        pendingAction={pendingAction}
        isClosed={isClosed}
        issueKey={issueKey}
        item={item}
        onPin={() => actions.pin(item.id)}
        onReply={isPhoneViewport ? actions.phoneReply : actions.reply}
        pinned={pinned}
        register={register}
        replyDisabled={composerSending}
        sendKey={sendKey}
        setExpanded={(open) => actions.setThreadOpen(item.root.id, open)}
        viewerLogin={shared.viewerLogin}
      />
    );
  }
  return (
    <li
      aria-current={current ? "true" : undefined}
      className="my-2 flex gap-3"
      data-turn={item.id}
      ref={register}
    >
      <div className="min-w-0 flex-1">
        {/* The wrapper takes the card's own top margin, which an urgent ask carries for its
            notch, so the corner mark sits on the card's edge either way. */}
        <div className="relative">
          <UnreadMark at={item.at} corner />
          {/* The margin shows this same open ask beside the document, so a full two-row
              composer here is the question, its options and its answer controls twice on one
              screen. The list is the record: it carries the compact density, whose options
              answer in one click and whose note field stays behind its own disclosure. The
              row's own thread seeds the card, so a page of asks makes no per-ask thread
              request. */}
          <AskCard
            ask={item.ask}
            currentReplyId={currentReplyId}
            initialThread={{ ask: item.ask, ...item.ask.thread }}
            initialThreadUpdatedAt={asksUpdatedAt}
            markRead
            thread="collapsed"
            variant="compact"
          />
        </div>
      </div>
      <TurnPin onPin={() => actions.pin(item.id)} pinned={pinned} />
    </li>
  );
}, sameTurn);

/**
 * The cards of the list drawn so far: the first of `shown`, more in each task after
 * (`useDrawnCount`), from the first again on another `resetKey` (another issue or filter), each
 * held until it comes near the screen (`HeldUntilNear`). A card drawn stays drawn while `shown`
 * holds it and the `resetKey` stands, whatever is listed above it. The steps are this component's
 * own state, so a step draws this list alone and not the tab around it: the tab's commit measures
 * the reader's place (`ViewportAnchor`, whose `enabled` reads the page's style to find what
 * scrolls) and draws the docked composer again, which on the largest issue cost each step 46 to
 * 76 ms at 390 px (dispatch://INFRA-7630). A step only adds cards below the ones drawn, so it moves
 * nothing above the reader, which is all a commit of the tab measures for. `turnProps` gives each
 * card's props as the tab's latest render defines them. The tab waits for the card a link names to
 * be on the page, so this tells it whether that card (`focusId`) is drawn (`onFocusDrawn`) each
 * time that changes, and the tab renders for it then alone.
 */
function DrawnTurns({
  cards,
  focusId,
  onFocusDrawn,
  resetKey,
  shown,
  turnProps,
}: {
  cards: NearCards;
  focusId: string | undefined;
  onFocusDrawn: (id: string | undefined) => void;
  resetKey: string;
  shown: readonly Conversation[];
  turnProps: (item: Conversation) => ConversationTurnProps;
}): ReactNode {
  const drawnCount = useDrawnCount(shown, resetKey);
  const focusAt = focusId === undefined ? -1 : shown.findIndex((item) => item.id === focusId);
  const focusDrawn = focusAt >= 0 && focusAt < drawnCount;
  useEffect(() => {
    onFocusDrawn(focusDrawn ? focusId : undefined);
  }, [focusDrawn, focusId, onFocusDrawn]);
  // Each card's element, kept for as long as the tab's render that defined `turnProps` and
  // `shown` stands: a step draws the elements of the cards it adds and hands React the very
  // element it drew every other card with, which React goes past without drawing its wrapper or
  // comparing its props, so a step allocates for its own cards alone. A render of the tab hands
  // a new `turnProps`, and every card's element is drawn anew from it.
  const elements = useMemo(() => new Map<string, ReactNode>(), [cards, shown, turnProps]);
  return shown.slice(0, drawnCount).map((item, index) => {
    const kept = elements.get(item.id);
    if (kept !== undefined) return kept;
    const element = (
      <HeldUntilNear cards={cards} first={index < FIRST_CARDS} id={item.id} key={item.id}>
        <ConversationTurn {...turnProps(item)} />
      </HeldUntilNear>
    );
    elements.set(item.id, element);
    return element;
  });
}

/**
 * The issue's Conversation. Its groups, in this order (the layout rule of
 * `packages/dispatch/web/src/AGENTS.md`, dispatch://INFRA-5200):
 *
 * 1. Composer: the docked `MentionComposer`. From `sm` up it sticks to the top of the column;
 *    below `sm` it is fixed at the foot of the screen, in the foot's page layer
 *    (`hooks/useFootInset.ts`), and grows upward with a refusal's row rather than sideways.
 * 2. Filter: All / Open / Closed, one segmented control at the right of its own row. Its three
 *    buttons stay together at every width; they never split across lines.
 * 3. Floating jump action: `Jump to latest`, one fixed button, a float of the foot's top layer.
 *    It is drawn only while the reader is away from the newest card and that card's head is off
 *    the screen, so it never covers the card it points at; at a narrow width it stands at the
 *    right edge of the content column, above the composer and the status corner.
 * 4. Turn list: the cards, newest first, one per line at every width; each card lays out its own
 *    groups, and a long word wraps inside its card. A line above it says each read that failed;
 *    the cards are drawn a few at a time, and a line under it says older comments are on their
 *    way while pages of them are out, or how many could not be read.
 * 5. Phone thread: below the phone breakpoint, an opened thread is a full-screen view over the
 *    list with its own composer at the foot; the list stays mounted under it, inert, and Back
 *    returns to it as it was.
 */
export function ConversationTab({
  issueArtifacts,
  focusItemId,
  isClosed,
  issueKey,
  onFirstPlacement,
  state,
  visible,
}: ConversationTabProps): ReactNode {
  const queryClient = useQueryClient();
  // Every composer this tab shows names its send with `sendKey`, or beneath it: the docked one
  // with the key itself, the phone thread's composer and a thread card's inline reply beneath it
  // (`usePhoneThread`'s `composerKey`, `threadReplySendKey`).
  // While one is out, every Reply holds, from Send's own task on (`sendingNow`, which matches a key
  // and every key beneath it): a Reply would put its prefill over the draft on its way, or swap the
  // composer that holds it for another. The request itself is frozen when Send starts
  // (`MentionComposer`), and the held-send store holds each send by its name, out or refused,
  // whatever unmounts its composer; this decides what the reader sees.
  const sendKey = useMemo<MutationKey>(() => ["conversation-composer", issueKey], [issueKey]);
  const { sending: composerSending, sendingNow } = useSending(sendKey);
  const store = useHeldSends();
  // Comments whose card's own reply the store holds, out or refused.
  const heldCardReplies = useHeldSendsUnder(threadRepliesSendKey(sendKey));
  const viewer = useQuery(whoAmIQuery());
  // The four reads the list is built from, each the issue's whole set once it has answered: a
  // conversation is listed however old it is, which no window of the event log could promise.
  // The asks are a read of this tab's own: this tab draws each ask's thread and asks the list
  // for it, where the margin and a document's decision blocks render the ask alone and read
  // `["asks", issueKey]` without one. Hence a key of its own - beneath that prefix, so every
  // `invalidateQueries({ queryKey: ["asks", key] })` already written reaches this read too.
  const asks = useQuery({
    queryKey: ["asks", issueKey, "thread"],
    queryFn: () => api.listIssueAskThreads(issueKey, "all"),
  });
  // The comments come a page of threads at a time, the newest activity first, and the tab walks
  // every page itself (below), drawing what has come while the rest is out: the largest issue
  // holds over a thousand threads, and one read of them all, drawn at once, crashed the page
  // (dispatch://INFRA-7630). The route answers no comment on an ask: the asks read carries
  // those, in each ask's thread.
  const comments = useInfiniteQuery(conversationCommentsQuery(issueKey));
  const { fetchNextPage, hasNextPage, isFetching, isFetchNextPageError } = comments;
  // The next page while one follows, the last read of one did not fail, and no read of the pages
  // is out: a refetch of the pages (an event's, a write's) is let finish rather than cancelled
  // by the next page's read, which would start over from the page it stands on.
  useEffect(() => {
    if (hasNextPage && !isFetching && !isFetchNextPageError) void fetchNextPage();
  }, [fetchNextPage, hasNextPage, isFetching, isFetchNextPageError]);
  const frontier = activityFrontier(comments.data, isFetchNextPageError);
  const { comments: commentRows, carried: carriedComments } = useCommentRows(comments.data);
  const messages = useQuery({
    queryKey: ["issue-messages", issueKey],
    queryFn: () => api.listIssueMessages(issueKey),
  });
  // Each version of each phase handoff, without its body; a card reads its body when expanded.
  const handoffs = useQuery({
    queryKey: ["handoffs", issueKey],
    queryFn: () => api.listHandoffs(issueKey),
  });
  const issueState = stateForIssue(state, issueKey);
  const lastReadSeq = issueState.last_read_seq;
  // The watermark as a moment: the first event the reader has not read. One row - the list is
  // ordered by activity, not by sequence, so the log is read for this and for the head alone.
  const unreadBoundary = useQuery({
    queryKey: ["events", issueKey, "unread-boundary", lastReadSeq],
    queryFn: () => api.getIssueEvents(issueKey, { after: lastReadSeq, limit: 1 }),
  });
  // The issue's head: what a dwell on the newest conversation marks read.
  const head = useQuery({
    queryKey: ["events", issueKey, "head"],
    queryFn: () => api.getIssueEvents(issueKey, { limit: 1, order: "desc" }),
  });
  const unreadFrom = unreadBoundary.data?.[0]?.created_at;
  const headSeq = head.data?.[0]?.seq ?? 0;
  const conversations = useMemo(
    () =>
      buildConversations({
        asks: asks.data ?? [],
        comments: commentRows,
        messages: messages.data ?? [],
        handoffs: handoffs.data ?? [],
        unreadFrom,
      }),
    [asks.data, commentRows, handoffs.data, messages.data, unreadFrom]
  );
  // The messages and comments the issue's reads hold, whatever the filter shows of them: a draft
  // a composer keeps for one goes back by its Reply, and one kept for a reply the reads no longer
  // hold is drawn itself (`ListedReplies`). Only once the messages and every page of the comments
  // have answered: until then a reply the reads do not hold yet may be one they will, and a host
  // that lists nothing lists every reply as standing (`MentionComposer`'s `listed`).
  const listed = useMemo(
    () =>
      messages.data === undefined || comments.data === undefined || hasNextPage
        ? undefined
        : listedReplies(messages.data, commentRows),
    [commentRows, comments.data, hasNextPage, messages.data]
  );
  const [filter, setFilter] = useState<ConversationFilter>("all");
  const isPhoneViewport = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const phone = usePhoneThread({
    isPhoneViewport,
    owner: { issueKey, kind: "issue" },
    sendKey,
    sendingNow,
  });
  // The comments whose thread the reader has open inline.
  const [openThreads, setOpenThreads] = useState<ReadonlySet<string>>(() => new Set());
  const setThreadOpen = useCallback((id: string, open: boolean) => {
    setOpenThreads((current) => {
      if (current.has(id) === open) return current;
      const next = new Set(current);
      if (open) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);
  // The comment whose editor is open in each thread, by the thread's root: the tab's rather than
  // a card's, since a phone's thread view draws its comment's card afresh each time it opens.
  // Back, then that comment's thread again, finds the editor open where the reader left it, with
  // what they wrote in it (`useKeptDrafts`'s `awayName`).
  const [editingIn, setEditingIn] = useState<ReadonlyMap<string, string>>(() => new Map());
  const setEditing = useCallback((rootId: string, id: string | undefined) => {
    setEditingIn((current) => {
      if (current.get(rootId) === id) return current;
      const next = new Map(current);
      if (id === undefined) next.delete(rootId);
      else next.set(rootId, id);
      return next;
    });
  }, []);
  // The conversation a deep link names, and the reply inside it when the link names one.
  const focus = useMemo(
    () =>
      focusConversation(focusItemId, {
        asks: asks.data ?? [],
        comments: commentRows,
        messages: messages.data ?? [],
        handoffs: handoffs.data ?? [],
      }),
    [asks.data, commentRows, focusItemId, handoffs.data, messages.data]
  );
  // While older pages of comments are out, the conversations at or after the newest activity the
  // pages have not read past (`activityFrontier`), plus previously read comment threads a refresh
  // moved past those pages: their cards stay mounted until the walk reads past them.
  const reached = useMemo(
    () =>
      frontier === undefined
        ? conversations
        : conversations.filter(
            (conversation) =>
              (conversation.kind === "comment" && carriedComments.has(conversation.root.id)) ||
              compareTimestamps(conversation.at, frontier) >= 0
          ),
    [carriedComments, conversations, frontier]
  );
  const shown = useMemo(
    () =>
      // One pass over the list in the order `buildConversations` gave it, newest activity first:
      // a conversation the reader has in hand is kept wherever the filter would have dropped it -
      // its thread open inline or full-screen, the phone thread composer holding a reply to it,
      // or its card's own reply held, out or refused, for its thread to show again - and keeps
      // its place in that order rather than falling in behind the conversations the filter took.
      reached.filter(
        (conversation) =>
          matchesFilter(conversation, filter) ||
          (conversation.kind === "comment" &&
            (openThreads.has(conversation.root.id) ||
              phone.holds(conversation.root.id) ||
              heldCardReplies.some((held) => held.request.replyTo?.id === conversation.root.id)))
      ),
    [filter, heldCardReplies, openThreads, phone.holds, reached]
  );
  // The card a link names (`focus`) once the list has drawn it (`DrawnTurns`), which a card far
  // down the list is some steps after it is shown. What reads the list as a whole - the unread
  // count, the jump, a landing's filter - reads `shown`; what needs a card on the page waits for
  // this.
  const [drawnFocus, setDrawnFocus] = useState<string>();
  // Counted over the list as shown, which is the list the pill acts on: it jumps to the first
  // card on the page, so a count taken over the whole set would name unread conversations the
  // filter is hiding and land on a card carrying no `New` mark.
  const unreadCount = shown.filter((conversation) => conversation.unread).length;
  // A landing overrides the filter: arriving at a conversation the current bucket hides resets
  // it to All, so a link never fails to land.
  useEffect(() => {
    if (focus === undefined || filter === "all") return;
    if (shown.some((conversation) => conversation.id === focus.id)) return;
    if (!reached.some((conversation) => conversation.id === focus.id)) return;
    setFilter("all");
  }, [filter, focus, reached, shown]);
  const phoneThread = useMemo(
    () =>
      phone.id === undefined
        ? undefined
        : shown.find(
            (item): item is Extract<Conversation, { kind: "comment" }> =>
              item.kind === "comment" && item.root.id === phone.id
          ),
    [phone.id, shown]
  );
  const phoneThreadDialog = useDialog<HTMLElement>({
    onClose: phone.leave,
    open: phoneThread !== undefined,
  });
  const commentActions = useCommentActionQueue({
    issue: issueKey,
    // Resolving a comment, or accepting or rejecting its suggestion, is the reader done with its
    // thread: once the server takes it, the thread closes. A refusal leaves the thread and the
    // reply the reader was writing as they were, and a thread whose own reply is out stays open,
    // which closing would unmount.
    onSuccess: ({ id, kind }) => {
      void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
      if (kind === "reopen") return;
      if (queryClient.isMutating({ mutationKey: threadReplySendKey(sendKey, id) }) > 0) return;
      setThreadOpen(id, false);
      if (phone.id === id) phone.hide();
    },
  });
  const [ownSendCount, setOwnSendCount] = useState(0);
  // The docked composer's reply. A message's Reply answers here at every width, and so does a
  // comment's above the phone layout - the same shared composer and send name
  // (`redirectedReplyTarget`'s doc comment explains why a Reply elsewhere while it holds a
  // refusal redirects onto that comment or message instead of overwriting its draft).
  const [replyTo, setReplyTo] = useHeldReplyTo(sendKey);
  const beginReply = (target: ReplyTarget): boolean => {
    if (sendingNow()) return false;
    const reply = redirectedReplyTarget(store, sendKey, target);
    setReplyTo(reply);
    return reply.id === target.id;
  };
  // The thread composer shows in the thread its reply answers, unless the reader's Cancel reply
  // put it away there (`parked`).
  const phoneReplyTargetsThread =
    phoneThread !== undefined &&
    phone.replyTo?.id === phoneThread.root.id &&
    phone.parked === undefined;
  // A thread reply put away over the docked composer's own draft is out of sight, so the docked
  // composer says it is kept, whose comment it answers, and how to go on with it: that comment's
  // Reply. Once the list no longer holds the comment, or holds it deleted - which takes no
  // reply - no Reply goes on with it, so the docked composer draws the reply itself, for the
  // reader to read or copy, with Discard my draft, and says which. It offers no Use it here: the
  // docked field holds a draft of its own, which is why the reply was put away rather than
  // carried there (`usePhoneThread`'s `cancelReply`), and Use it here would write over it.
  let parkedNotice: ReactNode;
  if (phone.parked !== undefined && phone.replyTo !== null) {
    const parkedFor = listed === undefined ? "standing" : listed.get(phone.replyTo.id);
    parkedNotice =
      parkedFor === "standing" ? (
        <p className={`text-sm ${textMutedOnSurfaceMuted}`} role="status">
          <KeptReply actor={phone.replyTo.actor} />
        </p>
      ) : (
        <DraftOffer
          body={phone.parked.body}
          drop={{ label: "Discard my draft", press: phone.dropParked }}
          lead={
            <GoneReply
              actor={phone.replyTo.actor}
              deleted={parkedFor === "deleted"}
              parentKind={phone.replyTo.parentKind}
            />
          }
          replacement={phone.parked.replacement}
        />
      );
  }
  // The list is on the page once each of the four reads has answered its first time, the comments
  // with their first page; until then `loading` hides it (the early return below) and withholds
  // `latestItemSeq`, so the two cannot drift apart. A read that failed hides nothing: the list
  // draws what the others returned and says which failed, so the first placement is spent on
  // the newest card of what is drawn. The number is the newest activity's own millisecond, since
  // the list is ordered by activity. Passed while a read is still pending, the hook's first
  // placement would find no card and scroll to the top, and a read answering last without
  // changing the newest time would leave the reader there (INFRA-303). A read counts once it has
  // answered, with its data or its failure (TanStack's `isFetched`), whatever it does after:
  // TanStack puts a failed read that holds no answer back to `pending` while it is fetched again
  // (a window focus, a Retry), and a list taken down for that would come back with the reader at
  // the top of the page and nothing to place them at the newest card (`e2e/phone-landing.e2e.ts`).
  const loading = ![asks, comments, messages, handoffs].every((read) => read.isFetched);
  const newestShown = loading ? undefined : shown.at(0);
  const latestItemSeq = newestShown === undefined ? undefined : Date.parse(newestShown.at);
  // Each read that failed, as the list says so: a first read that failed, or a read again of it
  // (an event's) - which leaves what it returned before on the list. A page of older comments
  // that failed is said under the list instead, where its threads would be. A failed read that is
  // fetched again is `pending` while it is out, so its line goes until it answers.
  const failures = [
    comments.isError && !isFetchNextPageError ? "Could not load the comments." : undefined,
    asks.isError ? "Could not load the questions." : undefined,
    messages.isError ? "Could not load the messages." : undefined,
    handoffs.isError ? "Could not load the handoffs." : undefined,
  ].filter((failure) => failure !== undefined);
  const olderLeft = comments.data?.pages.at(-1)?.remaining ?? 0;
  // The list of turns, held in state so the hooks watch the node the list has now: the list is
  // unmounted while the reads are out.
  const [turnList, setTurnList] = useState<HTMLElement | null>(null);
  // Which cards have come near the screen: a card far from it holds the reads of the references
  // it draws until it does (`near-cards.tsx`).
  const nearCards = useNearCards(turnList);
  const follow = useFollowLatest({
    enabled: visible,
    latestItemSeq,
    turnList,
    onFirstPlacement,
    ownSendCount,
  });
  // One store for the tab's life, which the context below hands down unchanged: a change of the
  // agent list (`TabAgents`, which reads it) or the boundary tells the components that read it,
  // and draws neither the tab nor any card (`tab-values.ts`).
  const tabValues = useTabValuesStore(unreadFrom);
  const scrolledToFocus = useRef<string | undefined>(undefined);
  // `Jump to latest` is a float of the foot's top layer (`hooks/useFootInset.ts` lists the foot's
  // layers and the elements in each) while it shows, which is only once the reads have loaded and
  // while no part of the newest card is in the visible band: a reader who sees the card the pill
  // carries them to has nothing to jump to, and the pill would cover that card
  // (dispatch://INFRA-5200).
  const jumpShown =
    !loading &&
    visible &&
    phoneThread === undefined &&
    !follow.atTop &&
    !follow.newestCardOnScreen &&
    shown.length > 0;
  const jumpRef = useRef<HTMLButtonElement>(null);
  useFootInset(jumpRef, jumpShown, "top");

  useEffect(() => {
    if (!visible || focus === undefined || scrolledToFocus.current === focus.id) {
      return;
    }
    // Nothing to anchor on until the card the link names is on the page: drawn, which a card far
    // down the list is some steps after it is shown (`drawnFocus`), and still shown, which the
    // list says of a card that has left it a commit after it left. The landing effect resets the
    // filter for one the current bucket hides, and the card's draw brings this effect back.
    // `shown` also changes whenever a thread opens (`openThreads` is one of its inputs), which is
    // when a named reply's own row mounts.
    if (drawnFocus !== focus.id || !shown.some((conversation) => conversation.id === focus.id)) {
      return;
    }
    // The reply the link names is the anchor when it names one; a card with no reply named, or
    // one whose reply is inside a collapsed thread, anchors on the card itself. Only the anchor
    // of the kind the link named ends the search: the effect below opens the named comment's
    // thread a commit later, so the first pass over a reply link finds the card alone, scrolls
    // there, and tries again - otherwise a marked reply far down a long thread would be left
    // below the fold.
    const reply =
      focus.replyId === undefined
        ? null
        : document.querySelector<HTMLElement>(`[data-reply][aria-current="true"]`);
    const anchor = reply ?? document.querySelector<HTMLElement>(`[data-turn="${focus.id}"]`);
    if (anchor !== null) {
      placeInView(anchor, { block: "center" });
      if (focus.replyId === undefined || reply !== null) {
        scrolledToFocus.current = focus.id;
      }
    }
  }, [drawnFocus, focus, shown, visible]);

  // A link to a comment (`/issues/<key>/comments/<id>`, from a Replies row, the Inbox, search or
  // a copied reference) opens that comment's thread as it lands, so its replies are on screen:
  // inline at a desktop width, the thread dialog on a phone. Once per link; the reader closes it
  // as any thread.
  const openedFocusThread = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!visible || focus === undefined || openedFocusThread.current === focus.id) return;
    if (drawnFocus !== focus.id) return;
    const root = shown.find(
      (item): item is Extract<Conversation, { kind: "comment" }> =>
        item.kind === "comment" && item.id === focus.id
    );
    if (root === undefined) return;
    openedFocusThread.current = focus.id;
    if (isPhoneViewport) phone.open(root.root.id);
    else setThreadOpen(root.root.id, true);
  }, [drawnFocus, focus, isPhoneViewport, phone.open, setThreadOpen, shown, visible]);

  // The issue's read mark, and the only writer of it: the newest conversation three-quarters on
  // screen for a second reads the issue through its head. A single watermark cannot say "I read
  // the third conversation only", so a dwell lower down writes nothing, and under-marking never
  // hides an unread conversation. The mark is a quiet write of the one write store
  // (`useSendMarkOnce`): made as the person reading, tried under its key until Dispatch decides
  // it, kept across a reload and never shown; one Dispatch refuses is sent again once the stored
  // mark changes. It names its issue, so an answer that lands after the reader moved on is put
  // where it belongs.
  // A thread opened full-screen on a phone covers the list and renders it `inert` and
  // `aria-hidden` (below), so the card behind it is nothing the reader can see: the list's own
  // copy of the newest card gives up the ref while a thread is open. A thread showing the
  // newest conversation is that conversation read, though, so the dialog's `CommentTurn`
  // carries the ref there (below) and the mark is written from the card the reader has on
  // screen. A comment link lands straight in that thread on a phone, and `usePhoneThread` adds
  // no history entry, so without that the browser's back and the drawer would leave the issue
  // unread for a reader who had just read its newest conversation in the thread.
  // A thread over any older conversation holds the mark until its own Back gives the list back:
  // the newest conversation is behind the thread, unread, and marking the issue read would also
  // move `lastReadSeq` under the reader - that value is in the `unreadBoundary` key above, so
  // the read re-entering `isPending` unmounts every `New` the list still draws and reflows it by
  // a row, under the list the reader is given back. The exits that write no mark for
  // such a thread are the ones that never give the list back: the browser's back and the
  // drawer. A dwell already counting when an older thread opens is cancelled rather than
  // completed, since `useDwell` drops its timers as `enabled` goes false.
  const newestId = conversations[0]?.id;
  // The thread the reader has open is the newest conversation itself, the one card the mark is
  // written from, so the dwell runs in the thread rather than waiting for Back.
  const phoneThreadIsNewest = phoneThread !== undefined && phoneThread.id === newestId;
  const [readThrough, setReadThrough] = useState<{
    readonly issueKey: string;
    readonly seq: number;
  }>();
  const read = readThrough?.issueKey === issueKey ? readThrough : undefined;
  const registerNewest = useDwell({
    enabled:
      visible &&
      (phoneThread === undefined || phoneThreadIsNewest) &&
      newestId !== undefined &&
      headSeq > 0,
    onDwell: () => setReadThrough({ issueKey, seq: headSeq }),
    resetKey: `${issueKey} ${newestId ?? ""} ${headSeq}`,
    shouldDwell: () => headSeq > Math.max(lastReadSeq, read?.seq ?? 0),
  });
  // The mark's answer goes over any read of the state still out, which was asked before it and
  // would put back the conversation's unread mark (`replaceQueryData`).
  useSendMarkOnce({
    mark: read === undefined ? undefined : { key: `${read.issueKey} ${read.seq}`, value: read },
    onSuccess: (next, mark) =>
      replaceQueryData<UserState>(queryClient, ["user-state"], (current) => ({
        ...current,
        [mark.issueKey]: next,
      })),
    request: (mark: { issueKey: string; seq: number }) =>
      issueStateRequest(mark.issueKey, { last_read_seq: mark.seq }),
    shouldSend: read !== undefined && read.seq > lastReadSeq,
    target: `read:issue:${issueKey}`,
    wake: lastReadSeq,
  });

  const pinConversation = (id: string) =>
    writePin(queryClient, issueKey, (dismissed) => ({
      id,
      op: isPinnedConversation(dismissed, id) ? "unpin" : "pin",
    }));

  // The cards' controls, as this render defines them, which the one object every card holds
  // (`actions`) calls through: set in a layout effect, so a press after any commit reaches the
  // closures of that commit.
  const latestActions: ConversationActions = {
    commentAction: (id, kind) => commentActions.mutateItem({ id, kind }),
    openPhoneThread: phone.open,
    phoneReply: phone.beginReply,
    pin: pinConversation,
    reply: beginReply,
    retryCommentAction: commentActions.retryItem,
    setEditing,
    setThreadOpen,
  };
  const actionsNow = useRef(latestActions);
  useLayoutEffect(() => {
    actionsNow.current = latestActions;
  });
  const actions = useMemo(
    (): ConversationActions => ({
      commentAction: (id, kind) => actionsNow.current.commentAction(id, kind),
      openPhoneThread: (rootId) => actionsNow.current.openPhoneThread(rootId),
      phoneReply: (target) => actionsNow.current.phoneReply(target),
      pin: (id) => actionsNow.current.pin(id),
      reply: (target) => actionsNow.current.reply(target),
      retryCommentAction: () => actionsNow.current.retryCommentAction(),
      setEditing: (rootId, id) => actionsNow.current.setEditing(rootId, id),
      setThreadOpen: (rootId, open) => actionsNow.current.setThreadOpen(rootId, open),
    }),
    []
  );
  const viewerLogin = viewer.data?.login ?? "";
  const shared = useMemo(
    (): TurnShared => ({
      actions,
      composerSending,
      isClosed,
      issueArtifacts,
      viewerLogin,
    }),
    [actions, composerSending, isClosed, issueArtifacts, viewerLogin]
  );
  // Each card's props, as this render defines them (`DrawnTurns`).
  const turnProps = (item: Conversation): ConversationTurnProps => {
    const current = item.id === focus?.id;
    const comment = item.kind === "comment" ? item : undefined;
    return {
      actionFailure:
        comment !== undefined && commentActions.actionFailure?.id === comment.root.id
          ? commentActions.actionFailure
          : undefined,
      asksUpdatedAt: item.kind === "ask" ? asks.dataUpdatedAt : 0,
      current,
      currentReplyId: current ? focus?.replyId : undefined,
      editingCommentId: comment === undefined ? undefined : editingIn.get(comment.root.id),
      expanded: comment !== undefined && openThreads.has(comment.root.id),
      hideReplyComposer:
        comment !== undefined &&
        replyTo?.parentKind === "comment" &&
        replyTo.id === comment.root.id,
      isPhoneViewport,
      issueKey,
      item,
      pendingAction: comment !== undefined && commentActions.pendingActionIds.has(comment.root.id),
      pinned: isPinnedConversation(issueState.dismissed ?? [], item.id),
      // A thread covering the list hides its copy of the newest card, so that copy gives up the
      // mark's ref while one is open; the thread's own card carries it below.
      register: item.id === newestId && phoneThread === undefined ? registerNewest : undefined,
      sendKey,
      shared,
    };
  };

  // Each return is drawn inside the tab's store, with the tab's read of the agent list
  // (`TabAgents`) at its head, so that read stays mounted from one return to the other.
  if (loading) {
    return (
      <TabValuesContext.Provider value={tabValues}>
        <TabAgents store={tabValues} visible={visible} />
        <p className={textMutedOnCanvas}>Loading conversation…</p>
      </TabValuesContext.Provider>
    );
  }

  // The reader's card keeps its viewport position across live updates - a reply arriving while
  // they browse, a pin reflow, the failed-operations banner, a card moving bucket - except while
  // they follow the newest conversation, where an arrival simply appears in place.
  return (
    <TabValuesContext.Provider value={tabValues}>
      <TabAgents store={tabValues} visible={visible} />
      <ViewportAnchor
        as="section"
        className="flex min-h-[60dvh] flex-col gap-3 pb-56 sm:pb-16 xl:pb-0"
        enabled={() => !follow.pinnedToTop()}
        item="data-turn"
        label="Conversation"
      >
        {/* Mounted, and hidden, while a phone thread covers it: its draft, a send it has out, that
          send's refusal and its reply are all still there on Back. A closed issue takes comments
          and message replies, so it shows and sends there as on an open one (`closed` hides only
          the kinds a closed issue refuses). `contents`, so the composer's own box stays the one
          that sticks. The thread composer's Cancel reply puts its draft here (`intake`). */}
        <div className="contents" hidden={phoneThread !== undefined}>
          <MentionComposer
            box="conversation-composer"
            closed={isClosed}
            docked
            intake={phone.dockedIntake}
            listed={listed}
            mutationKey={sendKey}
            notice={parkedNotice}
            onCancelReply={() => setReplyTo(null)}
            onClose={() => setReplyTo(null)}
            onSent={() => {
              setReplyTo(null);
              setOwnSendCount((count) => count + 1);
            }}
            owner={{ issueKey, kind: "issue" }}
            replyParent={replyParentOf(replyTo, commentRows, messages.data ?? [])}
            replyTo={replyTo}
          />
        </div>
        {/* All / Open / Closed, the one control over the list. It starts on All every visit: a
          reader who filtered yesterday still meets the whole conversation today. */}
        <div className="flex items-center justify-end">
          <fieldset
            aria-label="Conversations"
            className={`flex rounded-md border ${secondaryButtonBorder}`}
          >
            {FILTERS.map(({ label, value }) => (
              <button
                aria-pressed={filter === value}
                className={`min-h-11 px-3 text-sm font-medium first:rounded-l-md last:rounded-r-md ${
                  filter === value
                    ? `${surfaceMutedBg} ${textPrimaryOnSurfaceMuted}`
                    : textSecondaryOnCanvas
                }`}
                key={value}
                onClick={() => setFilter(value)}
                type="button"
              >
                {label}
              </button>
            ))}
          </fieldset>
        </div>
        {/* The pill floats at an edge the docked composer leaves free, so it covers none of the
          composer's controls; below `sm` that edge is the right edge of the content column
          itself rather than a margin outside it, which is why a card under the pill is covered
          at all. The pill is a float of the foot's top layer (`web/src/hooks/useFootInset.ts`
          lists the foot's layers and the elements in each): it stands 1rem above the status
          layer's property, which the hook chooses so the pill lies over no foot element and
          stays on the screen, however a refusal's row grows a composer, and never lower than its
          floor (`--foot-floor`, which its classes set per breakpoint). The list scrolls behind the
          pill as it scrolls behind any floating control, so a card crossing that foot band passes
          under it: while the card is there the pill covers its Reply and Pin. That cover lasts no
          longer than the passage - scrolling the card on clears it, and so does the pill's own
          tap, which jumps to the latest and takes the pill off the screen. The newest card is
          never one of them: the pill is gone while any part of that card is in the visible band
          (`newestCardOnScreen`), because a reader who can see the card the pill carries them to
          has nothing to jump to, and a pill over it would cover the one card whose Accept and
          Reject, or whose Reply and Pin, the reader is looking at - however tall the card is
          (dispatch://INFRA-5200). A thread opened
          full-screen covers the Conversation the pill acts on, and its own composer sits at the
          foot, so the pill waits for Back. */}
        {jumpShown ? (
          <button
            className={`fixed right-6 bottom-[max(var(--foot-floor),calc(var(--foot-status-inset,0px)_+_1rem))] z-20 min-h-11 rounded-full px-4 text-sm font-semibold whitespace-nowrap shadow-lg [--foot-floor:5rem] sm:[--foot-floor:9rem] xl:[--foot-floor:6rem] ${primaryButtonBg} ${primaryButtonHoverBg}`}
            data-testid="jump-to-latest"
            onClick={follow.jumpToLatest}
            ref={jumpRef}
            type="button"
          >
            Jump to latest{unreadCount === 0 ? "" : ` · ${unreadCount} new`}
          </button>
        ) : null}
        {/* Each read that failed, said above the cards the other reads returned. */}
        {failures.map((failure) => (
          <p className={`text-sm ${dangerText}`} key={failure} role="alert">
            {failure}
          </p>
        ))}
        <ol
          // The hooks watch this list's newest card for the pill (`use-follow-latest.ts`) and each
          // card's nearness to the screen (`near-cards.tsx`).
          ref={setTurnList}
          aria-hidden={phoneThread === undefined ? undefined : true}
          aria-label="Conversation turns"
          className="flex flex-col gap-1"
          inert={phoneThread === undefined ? undefined : true}
        >
          <DrawnTurns
            cards={nearCards}
            focusId={focus?.id}
            onFocusDrawn={setDrawnFocus}
            resetKey={`${issueKey} ${filter}`}
            shown={shown}
            turnProps={turnProps}
          />
        </ol>
        {/* The older comment threads: said to be on their way while pages of them are out, and
          how many could not be read where a page of them failed. */}
        {isFetchNextPageError ? (
          <p className={`text-sm ${dangerText}`} role="alert">
            Could not load {olderLeft} older comment {olderLeft === 1 ? "thread" : "threads"}.
          </p>
        ) : hasNextPage ? (
          <p className={`text-sm ${textMutedOnCanvas}`} role="status">
            Loading older comments…
          </p>
        ) : null}
        {/* The thread view stays mounted, hidden, while its reply composer holds a reply: Back, or
          another comment's thread, leaves that composer - its draft, a send it has out and the
          send's refusal - where reopening the comment's thread finds it. Its Cancel reply is the
          reader's own move to the issue's address, so the draft goes to the docked composer
          (`cancelReply`), or, while that one holds a draft of its own, stays put away here for
          the comment's Reply; a send that landed, or a Discard, leaves nothing to carry
          (`endReply`). */}
        {phoneThread === undefined && phone.replyTo === null ? null : (
          <section
            aria-label="Thread"
            aria-modal="true"
            className={`fixed inset-0 z-20 flex flex-col ${card}`}
            hidden={phoneThread === undefined}
            ref={phoneThreadDialog.containerRef}
            role="dialog"
          >
            <header className={`flex items-center border-b px-4 py-3 ${borderDefault}`}>
              <button
                className={`min-h-11 text-sm font-medium disabled:cursor-not-allowed disabled:opacity-50 ${textPrimaryOnSurface}`}
                disabled={phone.cardReplySending}
                onClick={phone.leave}
                type="button"
              >
                Back
              </button>
            </header>
            {phoneThread === undefined ? null : (
              <ol className="min-h-0 flex-1 overflow-y-auto px-4 pb-32">
                <CommentTurn
                  actionFailure={
                    commentActions.actionFailure?.id === phoneThread.root.id
                      ? commentActions.actionFailure
                      : undefined
                  }
                  issueArtifacts={issueArtifacts}
                  composerClassName={`fixed inset-x-0 bottom-0 z-20 border-t px-4 pt-4 pb-2 ${FOOT_COMPOSER_FRAME_BOUND} ${card} ${borderDefault}`}
                  current={phoneThread.id === focus?.id}
                  currentReplyId={phoneThread.id === focus?.id ? focus?.replyId : undefined}
                  viewerLogin={viewerLogin}
                  editingCommentId={editingIn.get(phoneThread.root.id)}
                  expanded={openThreads.has(phoneThread.root.id)}
                  forceExpanded
                  hideReplyComposer={phoneReplyTargetsThread}
                  hideUnreadMark
                  isClosed={isClosed}
                  issueKey={issueKey}
                  item={phoneThread}
                  isPhone
                  key={phoneThread.id}
                  onAction={(id, kind) => commentActions.mutateItem({ id, kind })}
                  onEditingChange={(id) => setEditing(phoneThread.root.id, id)}
                  onPhoneThreadToggle={phone.leave}
                  onRetryAction={commentActions.retryItem}
                  pendingAction={commentActions.pendingActionIds.has(phoneThread.root.id)}
                  onPin={() => pinConversation(phoneThread.id)}
                  onReply={phone.beginReply}
                  pinned={isPinnedConversation(issueState.dismissed ?? [], phoneThread.id)}
                  register={phoneThreadIsNewest ? registerNewest : undefined}
                  replyDisabled={composerSending}
                  sendKey={sendKey}
                  setExpanded={(open) => setThreadOpen(phoneThread.root.id, open)}
                />
              </ol>
            )}
            {phone.replyTo === null ? null : (
              <div hidden={!phoneReplyTargetsThread}>
                <MentionComposer
                  box="phone-thread-composer"
                  closed={isClosed}
                  frame={`fixed inset-x-0 bottom-0 z-20 border-t px-4 pt-4 pb-2 ${FOOT_COMPOSER_FRAME_BOUND} ${card} ${borderDefault}`}
                  intake={phone.threadIntake}
                  listed={listed}
                  mutationKey={phone.composerKey}
                  onCancelReply={phone.cancelReply}
                  onClose={phone.endReply}
                  onSent={() => {
                    phone.endReply();
                    setOwnSendCount((count) => count + 1);
                  }}
                  owner={{ issueKey, kind: "issue" }}
                  replyParent={replyParentOf(phone.replyTo, commentRows, messages.data ?? [])}
                  replyTo={phone.replyTo}
                />
              </div>
            )}
          </section>
        )}
        {/* Nothing to list only where every read answered and no page of older comments is out. */}
        {shown.length === 0 && failures.length === 0 && !hasNextPage ? (
          <p className={textMutedOnCanvas}>No conversations yet.</p>
        ) : null}
      </ViewportAnchor>
    </TabValuesContext.Provider>
  );
}
