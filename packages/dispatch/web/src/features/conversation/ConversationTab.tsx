import { type MutationKey, useQuery, useQueryClient } from "@tanstack/react-query";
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
import { useNearCards } from "../../lib/near-cards";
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
  buildConversations,
  type Conversation,
  type ConversationFilter,
  compareConversationPositions,
  focusConversation,
  isUnread,
  listedReplies,
  matchesFilter,
} from "./conversation-model";
import {
  conversationAskThreadsKey,
  conversationUnreadQuery,
  useConversationThreadPages,
} from "./conversation-pages";
import { DEFERRED_TURN, useDeferredTurns } from "./deferred-turns";
import {
  redirectedReplyTarget,
  useHeldReplyTo,
  useHeldSends,
  useHeldSendsUnder,
} from "./held-sends";
import { DraftOffer } from "./KeptDraftOffers";
import { GoneReply, KeptReply } from "./KeptReply";
import { MentionComposer } from "./MentionComposer";
import { TabAgents, TabValuesContext, useTabValuesStore } from "./tab-values";
import { useFollowLatest } from "./use-follow-latest";
import { threadRepliesSendKey, threadReplySendKey, usePhoneThread } from "./usePhoneThread";

interface ConversationTabProps {
  issueArtifacts: ReadonlyMap<string, IssueDocumentAddress>;
  focusItemId?: string;
  isClosed: boolean;
  issueKey: string;
  onFirstPlacement?: () => void;
  state: UserState | undefined;
  visible: boolean;
}

const FILTERS: readonly { readonly label: string; readonly value: ConversationFilter }[] = [
  { label: "All", value: "all" },
  { label: "Open", value: "open" },
  { label: "Closed", value: "closed" },
];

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
  const sendKey = useMemo<MutationKey>(() => ["conversation-composer", issueKey], [issueKey]);
  const { sending: composerSending, sendingNow } = useSending(sendKey);
  const store = useHeldSends();
  const heldCardReplies = useHeldSendsUnder(threadRepliesSendKey(sendKey));
  const viewer = useQuery(whoAmIQuery());
  const {
    asksFailed,
    askRows,
    commentsComplete,
    commentsFailed,
    commentRows,
    frontier,
    hasOlder,
    isFetchingNextPage,
    loadOlder,
    olderBusy,
    olderError,
    olderKind,
    olderLeft,
    threadsFetched,
    unreadFrontier,
  } = useConversationThreadPages(issueKey);
  const messages = useQuery({
    queryKey: ["issue-messages", issueKey],
    queryFn: () => api.listIssueMessages(issueKey),
  });
  const handoffs = useQuery({
    queryKey: ["handoffs", issueKey],
    queryFn: () => api.listHandoffs(issueKey),
  });
  const sidesFetched = messages.isFetched && handoffs.isFetched;
  const loading = !(threadsFetched && sidesFetched);
  const drawn = threadsFetched && (sidesFetched || focusItemId === undefined);
  const lateSides = useRef(false);
  useLayoutEffect(() => {
    lateSides.current = drawn && !sidesFetched;
  });
  const issueState = stateForIssue(state, issueKey);
  const lastReadSeq = issueState.last_read_seq;
  const unreadBoundary = useQuery({
    queryKey: ["events", issueKey, "unread-boundary", lastReadSeq],
    queryFn: () => api.getIssueEvents(issueKey, { after: lastReadSeq, limit: 1 }),
  });
  const head = useQuery({
    queryKey: ["events", issueKey, "head"],
    queryFn: () => api.getIssueEvents(issueKey, { limit: 1, order: "desc" }),
  });
  const unreadFrom = unreadBoundary.data?.[0]?.created_at;
  const headSeq = head.data?.[0]?.seq ?? 0;
  const conversations = useMemo(
    () =>
      buildConversations({
        asks: askRows,
        comments: commentRows,
        messages: messages.data ?? [],
        handoffs: handoffs.data ?? [],
      }),
    [askRows, commentRows, handoffs.data, messages.data]
  );
  const listed = useMemo(
    () =>
      messages.data === undefined || !commentsComplete
        ? undefined
        : listedReplies(messages.data, commentRows),
    [commentRows, commentsComplete, messages.data]
  );
  const [filter, setFilter] = useState<ConversationFilter>("all");
  const isPhoneViewport = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const phone = usePhoneThread({
    isPhoneViewport,
    owner: { issueKey, kind: "issue" },
    sendKey,
    sendingNow,
  });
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
  const focus = useMemo(
    () =>
      focusConversation(focusItemId, {
        asks: askRows,
        comments: commentRows,
        messages: messages.data ?? [],
        handoffs: handoffs.data ?? [],
      }),
    [askRows, commentRows, focusItemId, handoffs.data, messages.data]
  );
  const revealed = useRef<{ issueKey: string; ids: ReadonlySet<string> } | undefined>(undefined);
  const reached = useMemo(
    () =>
      frontier === undefined
        ? conversations
        : conversations.filter(
            (conversation) =>
              (revealed.current?.issueKey === issueKey &&
                revealed.current.ids.has(conversation.id)) ||
              compareConversationPositions(conversation, frontier) <= 0
          ),
    [conversations, frontier, issueKey]
  );
  useEffect(() => {
    if (loading) return;
    revealed.current = { issueKey, ids: new Set(reached.map((conversation) => conversation.id)) };
  }, [issueKey, loading, reached]);
  useEffect(() => {
    if (!visible || loading || olderError) return;
    if (
      focusItemId !== undefined &&
      (focus === undefined || !reached.some((conversation) => conversation.id === focus.id))
    ) {
      loadOlder();
    }
  }, [focus, focusItemId, loadOlder, loading, olderError, reached, visible]);
  const shown = useMemo(
    () =>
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
  const [drawnFocus, setDrawnFocus] = useState<string>();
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
  const [replyTo, setReplyTo, replyKept] = useHeldReplyTo(sendKey);
  const beginReply = (target: ReplyTarget): boolean => {
    if (sendingNow()) return false;
    const reply = redirectedReplyTarget(store, sendKey, target);
    setReplyTo(reply);
    return reply.id === target.id;
  };
  const quoteMessage: QuoteReply = (target, blocks) => {
    if (beginReply(target)) quoteInto(sendKey, blocks);
  };
  const phoneReplyTargetsThread =
    phoneThread !== undefined &&
    phone.replyTo?.id === phoneThread.root.id &&
    phone.parked === undefined;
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
  const newestShown = drawn ? shown.at(0) : undefined;
  const latestItemSeq = newestShown === undefined ? undefined : Date.parse(newestShown.at);
  const failures = [
    commentsFailed ? "Could not load the comments." : undefined,
    asksFailed ? "Could not load the questions." : undefined,
    messages.isError ? "Could not load the messages." : undefined,
    handoffs.isError ? "Could not load the handoffs." : undefined,
  ].filter((failure) => failure !== undefined);
  const [turnList, setTurnList] = useState<HTMLElement | null>(null);
  const turnScroller = useMemo<RefObject<HTMLElement | null>>(
    () => ({
      get current() {
        return turnList === null ? null : whatScrolls(turnList);
      },
    }),
    [turnList]
  );
  const nearCards = useNearCards(turnList, {
    attribute: "data-turn",
    root: null,
    skip: DEFERRED_TURN,
  });
  const deferredTurns = useDeferredTurns(turnList, "data-turn");
  const follow = useFollowLatest({
    enabled: visible,
    latestItemSeq,
    turnList,
    onFirstPlacement,
    ownSendCount,
  });
  const olderEdge = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const edge = olderEdge.current;
    if (edge === null || !visible || follow.atTop || olderError || phoneThread !== undefined) {
      return;
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) loadOlder();
      },
      { root: turnScroller.current }
    );
    observer.observe(edge);
    return () => observer.disconnect();
  }, [follow.atTop, hasOlder, loadOlder, loading, olderError, phoneThread, turnScroller, visible]);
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
  const tabValues = useTabValuesStore(unreadFrom, deliveryTargets);
  const scrolledToFocus = useRef<string | undefined>(undefined);
  const awayFromLatest =
    drawn && visible && phoneThread === undefined && !follow.atTop && !follow.newestCardOnScreen;
  const needsUnreadCount =
    awayFromLatest &&
    hasOlder &&
    unreadFrom !== undefined &&
    (unreadFrontier === undefined || compareTimestamps(unreadFrontier, unreadFrom) >= 0);
  const remoteUnread = useQuery(
    conversationUnreadQuery(issueKey, needsUnreadCount ? unreadFrom : undefined, filter)
  );
  let unreadCount = remoteUnread.data ?? 0;
  if (!needsUnreadCount) {
    for (const item of shown) {
      if (isUnread(item.at, unreadFrom)) unreadCount += 1;
    }
  } else if (remoteUnread.data !== undefined) {
    for (const item of conversations) {
      if (
        item.kind !== "comment" &&
        item.kind !== "ask" &&
        matchesFilter(item, filter) &&
        isUnread(item.at, unreadFrom)
      ) {
        unreadCount += 1;
      }
    }
    for (const item of shown) {
      if (
        item.kind === "comment" &&
        !matchesFilter(item, filter) &&
        isUnread(item.at, unreadFrom)
      ) {
        unreadCount += 1;
      }
    }
  }
  const jumpShown = awayFromLatest && (shown.length > 0 || unreadCount > 0);
  const jumpRef = useRef<HTMLButtonElement>(null);
  useFootInset(jumpRef, jumpShown, "top");
  useFloatEdges(jumpRef, jumpShown);

  useEffect(() => {
    if (!visible || focus === undefined || scrolledToFocus.current === focus.id) {
      return;
    }
    if (drawnFocus !== focus.id || !shown.some((conversation) => conversation.id === focus.id)) {
      return;
    }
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

  const newestId = conversations[0]?.id;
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
        queryClient.getQueryState(conversationAskThreadsKey(issueKey))?.dataUpdatedAt,
      viewerLogin,
    }),
    [actions, composerSending, isClosed, issueArtifacts, issueKey, queryClient, viewerLogin]
  );
  const focusId = focus?.id;
  const focusReplyId = focus?.replyId;
  const commentReplyId = replyTo?.parentKind === "comment" ? replyTo.id : undefined;
  const phoneOpen = phoneThread !== undefined;
  const dismissed = state?.[issueKey]?.dismissed;
  const { actionFailure, pendingActionIds } = commentActions;
  const turnProps = useCallback(
    (item: Conversation): ConversationTurnProps => {
      const current = item.id === focusId;
      const rootId = item.kind === "comment" ? item.root.id : undefined;
      return {
        actionFailure:
          rootId !== undefined && actionFailure?.id === rootId ? actionFailure : undefined,
        current,
        currentReplyId: current ? focusReplyId : undefined,
        editingCommentId: rootId === undefined ? undefined : editingIn.get(rootId),
        expanded: rootId !== undefined && openThreads.has(rootId),
        hideReplyComposer: rootId !== undefined && rootId === commentReplyId,
        isPhoneViewport,
        issueKey,
        item,
        pendingAction: rootId !== undefined && pendingActionIds.has(rootId),
        pinned: dismissed != null && isPinnedConversation(dismissed, item.id),
        register: item.id === newestId && !phoneOpen ? registerNewest : undefined,
        sendKey,
        shared,
      };
    },
    [
      actionFailure,
      commentReplyId,
      dismissed,
      editingIn,
      focusId,
      focusReplyId,
      isPhoneViewport,
      issueKey,
      newestId,
      openThreads,
      pendingActionIds,
      phoneOpen,
      registerNewest,
      sendKey,
      shared,
    ]
  );

  return (
    <TabValuesContext.Provider value={tabValues}>
      <TabAgents deliveryTargets={deliveryTargets} store={tabValues} visible={visible} />
      {!drawn ? (
        <p className={textMutedOnCanvas}>Loading conversation…</p>
      ) : (
        <ViewportAnchor
          as="section"
          className="flex min-h-[60dvh] flex-col gap-3 pb-56 sm:pb-16 xl:pb-0"
          enabled={() =>
            visible && phoneThread === undefined && (lateSides.current || !follow.pinnedToTop())
          }
          item="data-turn"
          label="Conversation"
          ownsScrollAnchoring="document"
          scroller={turnScroller}
        >
          {}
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
          {}
          <div className="flex items-center justify-end gap-3">
            {sidesFetched ? null : (
              <p className={`mr-auto text-sm ${textMutedOnCanvas}`} role="status">
                {messages.isFetched
                  ? "Loading handoffs…"
                  : handoffs.isFetched
                    ? "Loading messages…"
                    : "Loading messages and handoffs…"}
              </p>
            )}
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
          {}
          {jumpShown ? (
            <button
              className={`fixed right-[var(--column-end,1.5rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] z-20 min-h-11 rounded-full px-4 text-sm font-semibold whitespace-nowrap shadow-lg [--foot-floor:5rem] sm:[--foot-floor:9rem] xl:[--foot-floor:6rem] ${primaryButtonBg} ${primaryButtonHoverBg}`}
              data-testid="jump-to-latest"
              onClick={follow.jumpToLatest}
              ref={jumpRef}
              type="button"
            >
              Jump to latest{unreadCount === 0 ? "" : ` · ${unreadCount} new`}
            </button>
          ) : null}
          {}
          {failures.map((failure) => (
            <p className={`text-sm ${dangerText}`} key={failure} role="alert">
              {failure}
            </p>
          ))}
          <ol
            ref={setTurnList}
            aria-hidden={phoneThread === undefined ? undefined : true}
            aria-label="Conversation turns"
            className="flex flex-col gap-1 [&>*]:shrink-0"
            inert={phoneThread === undefined ? undefined : true}
          >
            <DrawnTurns
              cards={nearCards}
              deferred={deferredTurns}
              focusId={focus?.id}
              onFocusDrawn={setDrawnFocus}
              resetKey={`${issueKey} ${filter}`}
              shown={shown}
              turnProps={turnProps}
            />
          </ol>
          {}
          {hasOlder && phoneThread === undefined ? (
            <div ref={olderEdge}>
              {olderError ? (
                <p className={`text-sm ${dangerText}`} role="alert">
                  Could not load {olderLeft} older {olderKind}{" "}
                  {olderLeft === 1 ? "thread" : "threads"}.
                </p>
              ) : isFetchingNextPage ? (
                <p className={`text-sm ${textMutedOnCanvas}`} role="status">
                  {olderKind === "comment" ? "Loading older comments…" : "Loading older questions…"}
                </p>
              ) : null}
              <button
                className={`min-h-11 px-3 text-sm ${textMutedOnCanvas}`}
                disabled={olderBusy}
                onClick={loadOlder}
                type="button"
              >
                Load older conversations
              </button>
            </div>
          ) : null}
          {}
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
          {}
          {shown.length === 0 && failures.length === 0 && !hasOlder && sidesFetched ? (
            <p className={textMutedOnCanvas} {...{ elementtiming: "issue-panel-empty" }}>
              No conversations yet.
            </p>
          ) : null}
        </ViewportAnchor>
      )}
    </TabValuesContext.Provider>
  );
});
