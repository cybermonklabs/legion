import {
  type MutationKey,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api, issueStateRequest } from "../../api/client";
import { anyPendingMutation } from "../../api/pending-writes";
import { whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { UserState } from "../../api/types";
import { firstFocusableIn } from "../../components/focus-place";
import { useFloatEdges } from "../../hooks/useColumnEdges";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { FOOT_COMPOSER_FRAME_BOUND, useFootInset } from "../../hooks/useFootInset";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import {
  textMutedOnCanvas,
  textPrimaryOnSurface,
  textPrimaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  primaryButtonBg,
  primaryButtonHoverBg,
  secondaryButtonBorder,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { placeInView, whatScrolls } from "../doc/readers-place";
import { writePin } from "../issue/pin-write";
import { isPinnedConversation, stateForIssue } from "../issue/pins";
import { useCommentActionQueue } from "../margin/useCommentActionQueue";
import { addressNames } from "../refs/agent-registry";
import { PHONE_VIEWPORT_QUERY, useDialog, useMediaQuery } from "../shell/useDialog";
import { useDwell } from "../shell/useDwell";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import { quoteInto } from "../threads/quote-reply";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";
import { CommentTurn, type IssueDocumentAddress, type QuoteReply } from "./ConversationCards";
import {
  type ConversationActions,
  type ConversationTurnProps,
  DrawnTurns,
  type TurnShared,
} from "./ConversationTurns";
import { type ReplyTarget, replyParentOf } from "./composer-model";
import {
  activityFrontier,
  conversationCommentsQuery,
  useCommentRows,
} from "./conversation-comments";
import {
  buildConversations,
  type Conversation,
  type ConversationFilter,
  focusConversation,
  isUnread,
  listedReplies,
  matchesFilter,
} from "./conversation-model";
import {
  redirectedReplyTarget,
  useHeldReplyTo,
  useHeldSends,
  useHeldSendsUnder,
} from "./held-sends";
import { DraftOffer } from "./KeptDraftOffers";
import { GoneReply, KeptReply } from "./KeptReply";
import { MentionComposer } from "./MentionComposer";
import { useNearCards } from "./near-cards";
import { TabAgents, TabValuesContext, useTabValuesStore } from "./tab-values";
import { useFollowLatest } from "./use-follow-latest";
import { threadRepliesSendKey, threadReplySendKey, usePhoneThread } from "./usePhoneThread";

interface ConversationTabProps {
  /** Every artifact on the issue by id - uploads and images as well as documents, which is
   *  what `IssuePage` has - and where each stands. A comment's anchor names one of them, and its
   *  link is built from it. */
  issueArtifacts: ReadonlyMap<string, IssueDocumentAddress>;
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

/**
 * The issue's Conversation. Its groups, in this order (the layout rule of
 * `packages/dispatch/web/src/AGENTS.md`):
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
 *
 * Memoized: the issue page draws it again at each answer of the issue read, every event of the
 * issue brings one, and the tab draws every card's wrapper again each time it renders. An answer
 * of the issue changes its props only where it changes what the tab shows of the issue: its key,
 * whether it is closed, its documents' places.
 */
export const ConversationTab = memo(function ConversationTab({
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
  // holds over a thousand threads, and one read of them all, drawn at once, would hold the page
  // for seconds.
  // The route answers no comment on an ask: the asks read carries those, in each ask's thread.
  const comments = useInfiniteQuery(conversationCommentsQuery(issueKey));
  const { fetchNextPage, hasNextPage, isFetching, isFetchNextPageError } = comments;
  // The next page while one follows, the last read of one did not fail, and no read of the pages
  // is out: a refetch of the pages (an event's, a write's) is let finish rather than cancelled
  // by the next page's read, which would start over from the page it stands on.
  useEffect(() => {
    if (hasNextPage && !isFetching && !isFetchNextPageError) void fetchNextPage();
  }, [fetchNextPage, hasNextPage, isFetching, isFetchNextPageError]);
  const frontier = activityFrontier(comments.data, isFetchNextPageError);
  const commentRows = useCommentRows(comments.data);
  const messages = useQuery({
    queryKey: ["issue-messages", issueKey],
    queryFn: () => api.listIssueMessages(issueKey),
  });
  // Each version of each phase handoff, without its body; a card reads its body when expanded.
  const handoffs = useQuery({
    queryKey: ["handoffs", issueKey],
    queryFn: () => api.listHandoffs(issueKey),
  });
  // The list is on the page once each of the four reads has answered its first time, the comments
  // with their first page; until then `loading` hides it and withholds
  // `latestItemSeq`, so the two cannot drift apart. A read that failed hides nothing: the list
  // draws what the others returned and says which failed, so the first placement is spent on
  // the newest card of what is drawn. The number is the newest activity's own millisecond, since
  // the list is ordered by activity. Passed while a read is still pending, the hook's first
  // placement would find no card and scroll to the top, and a read answering last without
  // changing the newest time would leave the reader there. A read counts once it has
  // answered, with its data or its failure (TanStack's `isFetched`), whatever it does after:
  // TanStack puts a failed read that holds no answer back to `pending` while it is fetched again
  // (a window focus, a Retry), and a list taken down for that would come back with the reader at
  // the top of the page and nothing to place them at the newest card (`e2e/phone-landing.e2e.ts`).
  const loading = ![asks, comments, messages, handoffs].every((read) => read.isFetched);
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
      }),
    [asks.data, commentRows, handoffs.data, messages.data]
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
  // A refreshed comments page can narrow the frontier after older cards were already revealed.
  // Keep those cards eligible across every conversation kind; the reader's filter still applies.
  const revealed = useRef<{ issueKey: string; ids: ReadonlySet<string> } | undefined>(undefined);
  const reached = useMemo(
    () =>
      frontier === undefined
        ? conversations
        : conversations.filter(
            (conversation) =>
              (revealed.current?.issueKey === issueKey &&
                revealed.current.ids.has(conversation.id)) ||
              compareTimestamps(conversation.at, frontier) >= 0
          ),
    [conversations, frontier, issueKey]
  );
  useEffect(() => {
    if (loading) return;
    revealed.current = { issueKey, ids: new Set(reached.map((conversation) => conversation.id)) };
  }, [issueKey, loading, reached]);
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
  const unreadCount = shown.filter((conversation) => isUnread(conversation.at, unreadFrom)).length;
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
  // The thread composer's own close - Cancel reply, Escape, Discard - takes it off the thread
  // view, which stays on the comment: the focus goes to that comment's Reply there, the control
  // that opened the composer. A send of the tab's holds that Reply, so the focus goes to Back
  // then, and to the thread's list while the card's own reply holds Back as well. A send that
  // lands hands the focus on itself (its held Send), so only the reader's own close is noted.
  const threadComposerClosed = useRef(false);
  const phoneThreadBack = useRef<HTMLButtonElement>(null);
  const phoneThreadList = useRef<HTMLOListElement>(null);
  const threadComposerLeft = useFocusHandOff(() => {
    const view = phoneThreadDialog.containerRef.current;
    if (view === null) return undefined;
    const reply = firstFocusableIn(view, (control) => control.hasAttribute("data-comment-reply"));
    if (reply !== undefined) return reply;
    const back = phoneThreadBack.current;
    if (back !== null && !back.disabled) return back;
    return phoneThreadList.current;
  }, threadComposerClosed);
  const commentActions = useCommentActionQueue({
    issue: issueKey,
    // Resolving a comment, or accepting or rejecting its suggestion, is the reader done with its
    // thread: once the server takes it, the thread closes. A refusal leaves the thread and the
    // reply the reader was writing as they were, and a thread whose own reply is out stays open,
    // which closing would unmount.
    // Accept and Reject are still drawn on the collapsed card until this re-read answers.
    // Keep the action pending through that read so the pressed button can hand its focus on.
    onSuccess: ({ id, kind }) => {
      const read = queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
      if (
        kind !== "reopen" &&
        !anyPendingMutation(queryClient, { mutationKey: threadReplySendKey(sendKey, id) })
      ) {
        setThreadOpen(id, false);
        if (phone.id === id) phone.hide();
      }
      return read;
    },
  });
  const [ownSendCount, setOwnSendCount] = useState(0);
  // The docked composer's reply. A message's Reply answers here at every width, and so does a
  // comment's above the phone layout - the same shared composer and send name
  // (`redirectedReplyTarget`'s doc comment explains why a Reply elsewhere while it holds a
  // refusal redirects onto that comment or message instead of overwriting its draft). A reply a
  // held send kept, drawn again as the Conversation mounts, takes no focus (`replyKept`).
  const [replyTo, setReplyTo, replyKept] = useHeldReplyTo(sendKey);
  const beginReply = (target: ReplyTarget): boolean => {
    if (sendingNow()) return false;
    const reply = redirectedReplyTarget(store, sendKey, target);
    setReplyTo(reply);
    return reply.id === target.id;
  };
  // Quote reply on a message's words: the docked composer answers the message, and the words go
  // at the end of what it holds (`threads/quote-reply.ts`). None while a send of the tab's is out:
  // the cards offer it only while none is (`ConversationTurn`'s `composerSending`).
  const quoteMessage: QuoteReply = (target, blocks) => {
    if (beginReply(target)) quoteInto(sendKey, blocks);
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
  // The box that carries the turns, read at each use as the follow hook reads its own
  // (`theBoxThatCarriesThem`): a reading column carries them only once they overflow it
  // (`whatScrolls`), so a card growing in a read of its own can hand them from the window to it.
  const turnScroller = useMemo<RefObject<HTMLElement | null>>(
    () => ({
      get current() {
        return turnList === null ? null : whatScrolls(turnList);
      },
    }),
    [turnList]
  );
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
  // The parties the cards' deliveries are aimed at - each message's target and each comment's
  // mention deliveries - whose states the tab reads to judge each delivery's capabilities
  // (`TabAgents`), and no other session.
  const deliveryTargets = useMemo(
    () =>
      addressNames([
        ...(messages.data ?? []).map((read) => read.message.target),
        ...commentRows.flatMap((comment) =>
          (comment.deliveries ?? []).map((delivery) => delivery.target)
        ),
      ]),
    [commentRows, messages.data]
  );
  // One store for the tab's life, which the context below hands down unchanged: a change of the
  // delivery targets' rows (`TabAgents`, which reads them) or the boundary tells the components
  // that read it, and draws neither the tab nor any card (`tab-values.ts`).
  const tabValues = useTabValuesStore(unreadFrom, deliveryTargets);
  const scrolledToFocus = useRef<string | undefined>(undefined);
  // `Jump to latest` is a float of the foot's top layer (`hooks/useFootInset.ts` lists the foot's
  // layers and the elements in each) while it shows, which is only once the reads have loaded and
  // while no part of the newest card is in the visible band: a reader who sees the card the pill
  // carries them to has nothing to jump to, and the pill would cover that card.
  const jumpShown =
    !loading &&
    visible &&
    phoneThread === undefined &&
    !follow.atTop &&
    !follow.newestCardOnScreen &&
    shown.length > 0;
  const jumpRef = useRef<HTMLButtonElement>(null);
  useFootInset(jumpRef, jumpShown, "top");
  useFloatEdges(jumpRef, jumpShown);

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
    quote: quoteMessage,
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
      quote: (target, blocks) => actionsNow.current.quote(target, blocks),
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
      readAskThreadSeedTime: () =>
        queryClient.getQueryState(["asks", issueKey, "thread"])?.dataUpdatedAt,
      viewerLogin,
    }),
    [actions, composerSending, isClosed, issueArtifacts, issueKey, queryClient, viewerLogin]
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

  // The reader's card, including a visible focused control inside it, keeps its viewport position
  // across live updates and children's asynchronous reads. Own anchoring uses that reading point
  // rather than the browser's choice of a node near the top. Following the newest conversation,
  // a hidden tab or a covering phone thread disables it and gives native anchoring back.
  return (
    <TabValuesContext.Provider value={tabValues}>
      <TabAgents deliveryTargets={deliveryTargets} store={tabValues} visible={visible} />
      {loading ? (
        <p className={textMutedOnCanvas}>Loading conversation…</p>
      ) : (
        <ViewportAnchor
          as="section"
          className="flex min-h-[60dvh] flex-col gap-3 pb-56 sm:pb-16 xl:pb-0"
          enabled={() => visible && phoneThread === undefined && !follow.pinnedToTop()}
          item="data-turn"
          label="Conversation"
          ownsScrollAnchoring="document"
          scroller={turnScroller}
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
              replyKept={replyKept}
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
          {/* The pill floats at the right edge of the page's column, the right edge of `<main>`'s
            content box (`--column-end`, `web/src/hooks/useColumnEdges.ts`): inside the column of
            the Conversation it acts on, at an edge the docked composer leaves free, so it covers
            none of the composer's controls, nor the margin's or its collapsed rail's beside the
            column. The pill is a float of the foot's top layer (`web/src/hooks/useFootInset.ts`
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
            Reject, or whose Reply and Pin, the reader is looking at - however tall the card is.
            A thread opened full-screen covers the Conversation the pill acts on, and its own
            composer sits at the foot, so the pill waits for Back. */}
          {jumpShown ? (
            <button
              className={`fixed right-[var(--column-end,1.5rem)] bottom-[max(var(--foot-floor),calc(var(--foot-status-inset,0px)_+_1rem))] z-20 min-h-11 rounded-full px-4 text-sm font-semibold whitespace-nowrap shadow-lg [--foot-floor:5rem] sm:[--foot-floor:9rem] xl:[--foot-floor:6rem] ${primaryButtonBg} ${primaryButtonHoverBg}`}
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
            // `[&>*]:shrink-0`: the list never shrinks a card. The section around it gives the list
            // a definite height, which the cards' own heights can overrun by a fraction of a pixel;
            // to shrink them by it, the browser measures the smallest height of each card that
            // changed, which for an open thread with a reply being typed is a layout of the whole
            // thread at each keystroke. No card is meant to be drawn shorter than what it holds.
            className="flex flex-col gap-1 [&>*]:shrink-0"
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
                  ref={phoneThreadBack}
                  type="button"
                >
                  Back
                </button>
              </header>
              {phoneThread === undefined ? null : (
                // Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
                // Chromium and WebKit do not: -1 takes that stop away. The thread's card holds its
                // controls from its head to its foot, the Tab stops that bring each part into view,
                // and the arrow keys scroll the list from any of them.
                <ol
                  className="min-h-0 flex-1 overflow-y-auto px-4 pb-32"
                  ref={phoneThreadList}
                  tabIndex={-1}
                >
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
                // Over a docked draft of its own, the reader's close puts the reply away and leaves
                // this box mounted, hidden. The ref lets go while the box is hidden, so the give-back
                // answers that close as it answers a removal: React detaches a ref before it writes
                // the element's `hidden`, while the focus is still inside the box.
                <div
                  hidden={!phoneReplyTargetsThread}
                  ref={phoneReplyTargetsThread ? threadComposerLeft : undefined}
                >
                  <MentionComposer
                    box="phone-thread-composer"
                    closed={isClosed}
                    frame={`fixed inset-x-0 bottom-0 z-20 border-t px-4 pt-4 pb-2 ${FOOT_COMPOSER_FRAME_BOUND} ${card} ${borderDefault}`}
                    intake={phone.threadIntake}
                    listed={listed}
                    mutationKey={phone.composerKey}
                    onCancelReply={(draft) => {
                      threadComposerClosed.current = true;
                      phone.cancelReply(draft);
                    }}
                    onClose={(byReader) => {
                      threadComposerClosed.current = byReader;
                      phone.endReply();
                    }}
                    onSent={() => {
                      phone.endReply();
                      setOwnSendCount((count) => count + 1);
                    }}
                    owner={{ issueKey, kind: "issue" }}
                    replyKept={phone.replyKept}
                    replyParent={replyParentOf(phone.replyTo, commentRows, messages.data ?? [])}
                    replyTo={phone.replyTo}
                  />
                </div>
              )}
            </section>
          )}
          {/* Nothing to list only where every read answered and no page of older comments is out. */}
          {shown.length === 0 && failures.length === 0 && !hasNextPage ? (
            <p className={textMutedOnCanvas} {...{ elementtiming: "issue-panel-empty" }}>
              No conversations yet.
            </p>
          ) : null}
        </ViewportAnchor>
      )}
    </TabValuesContext.Provider>
  );
});
