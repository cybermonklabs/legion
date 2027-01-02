import { Button, type Segment } from "@legion/design/ui";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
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
import { continuingRead } from "../../api/continued-read";
import { anyPendingMutation } from "../../api/pending-writes";
import { whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { CommentWithTrees, UserState } from "../../api/types";
import { firstFocusableIn, focusLost, ownStopOf } from "../../components/focus-place";
import { JumpToLatest } from "../../components/JumpToLatest";
import { SegmentedControl } from "../../components/SegmentedControl";
import { useFloatEdges } from "../../hooks/useColumnEdges";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { FOOT_COMPOSER_FRAME_BOUND, useFootInset } from "../../hooks/useFootInset";
import { useSending } from "../../hooks/useSending";
import { useNearCards } from "../../lib/near-cards";
import { compareTimestamps } from "../../lib/timestamps";
import { PHONE_THREAD_ATTRIBUTE } from "../../lib/timing-contract";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { placeInView, whatScrolls } from "../doc/readers-place";
import { writePin } from "../issue/pin-write";
import { isPinnedConversation, stateForIssue } from "../issue/pins";
import { useCommentActionQueue } from "../margin/useCommentActionQueue";
import { addressNames } from "../refs/agent-registry";
import { AppDialog } from "../shell/AppDialog";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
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
import { issueComposerKey, type ReplyTarget, replyParentOf } from "./composer-model";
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
  listedReplies,
  matchesFilter,
} from "./conversation-model";
import { useListRead } from "./failed-read-line";
import {
  redirectedReplyTarget,
  useHeldReplyTo,
  useHeldSends,
  useHeldSendsUnder,
} from "./held-sends";
import { DraftOffer } from "./KeptDraftOffers";
import { GoneReply, KeptReply } from "./KeptReply";
import { MentionComposer } from "./MentionComposer";
import { isUnread, TabAgents, TabValuesContext, useTabValuesStore } from "./tab-values";
import { NEWEST_TURN_SELECTOR, useFollowLatest } from "./use-follow-latest";
import { threadRepliesSendKey, threadReplySendKey, usePhoneThread } from "./usePhoneThread";
import { useIssueDocumentQuote } from "./useQuoteIntake";

interface ConversationTabProps {
  issueArtifacts: ReadonlyMap<string, IssueDocumentAddress>;
  focusItemId?: string;
  isClosed: boolean;
  issueKey: string;
  onFirstPlacement?: () => void;
  state: UserState | undefined;
  visible: boolean;
}

const NO_COMMENTS: CommentWithTrees[] = [];

const FILTERS = [
  { label: "All", value: "all" },
  { label: "Open", value: "open" },
  { label: "Closed", value: "closed" },
] as const satisfies readonly Segment<ConversationFilter>[];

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
  const sendKey = useMemo(() => issueComposerKey(issueKey, false), [issueKey]);
  const { sending: composerSending, sendingNow } = useSending(sendKey);
  const store = useHeldSends();
  const heldCardReplies = useHeldSendsUnder(threadRepliesSendKey(sendKey));
  const viewer = useQuery(whoAmIQuery());
  const asksKey = ["asks", issueKey, "thread"];
  const asks = useQuery({
    queryKey: asksKey,
    queryFn: () => api.listIssueAskThreads(issueKey, "all"),
  });
  const asksRead = useListRead("questions", asksKey, asks);
  const drawnAsks = asksRead.refused ? undefined : asks.data;
  const commentsQuery = conversationCommentsQuery(issueKey);
  const comments = useInfiniteQuery(commentsQuery);
  const commentsRead = useListRead("comments", commentsQuery.queryKey, comments);
  const drawnComments = commentsRead.refused ? undefined : comments.data;
  const { fetchNextPage, hasNextPage, isFetching, isFetchNextPageError } = comments;
  useEffect(() => {
    if (hasNextPage && !isFetching && !isFetchNextPageError)
      void continuingRead(queryClient, commentsQuery.queryKey, () =>
        fetchNextPage({ cancelRefetch: false })
      );
  });
  const frontier = activityFrontier(drawnComments, isFetchNextPageError);
  const commentRows = useCommentRows(comments.data);
  const drawnCommentRows = commentsRead.refused ? NO_COMMENTS : commentRows;
  const messagesKey = ["issue-messages", issueKey];
  const messages = useQuery({
    queryKey: messagesKey,
    queryFn: () => api.listIssueMessages(issueKey),
  });
  const messagesRead = useListRead("messages", messagesKey, messages);
  const drawnMessages = messagesRead.refused ? undefined : messages.data;
  const handoffsKey = ["handoffs", issueKey];
  const handoffs = useQuery({
    queryKey: handoffsKey,
    queryFn: () => api.listHandoffs(issueKey),
  });
  const handoffsRead = useListRead("handoffs", handoffsKey, handoffs);
  const drawnHandoffs = handoffsRead.refused ? undefined : handoffs.data;
  const loading = ![asks, comments, messages, handoffs].every((read) => read.isFetched);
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
        asks: drawnAsks ?? [],
        comments: drawnCommentRows,
        messages: drawnMessages ?? [],
        handoffs: drawnHandoffs ?? [],
      }),
    [drawnAsks, drawnCommentRows, drawnHandoffs, drawnMessages]
  );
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
  const documentQuote = useIssueDocumentQuote(issueKey, false, () => {
    if (!visible || loading) return false;
    if (phone.id !== undefined) phone.hide();
    return true;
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
        asks: drawnAsks ?? [],
        comments: drawnCommentRows,
        messages: drawnMessages ?? [],
        handoffs: drawnHandoffs ?? [],
      }),
    [drawnAsks, drawnCommentRows, focusItemId, drawnHandoffs, drawnMessages]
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
              compareTimestamps(conversation.at, frontier) >= 0
          ),
    [conversations, frontier, issueKey]
  );
  useEffect(() => {
    if (loading) return;
    revealed.current = { issueKey, ids: new Set(reached.map((conversation) => conversation.id)) };
  }, [issueKey, loading, reached]);
  const rereadComments = () => queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
  const commentActions = useCommentActionQueue({
    comments: commentRows,
    issue: issueKey,
    onError: () => void rereadComments(),
    onSuccess: ({ id, kind }) => {
      const read = rereadComments();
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
  const { actionFailures } = commentActions;
  const shown = useMemo(
    () =>
      reached.filter(
        (conversation) =>
          matchesFilter(conversation, filter) ||
          (conversation.kind === "comment" &&
            ((filter === "open" && actionFailures.has(conversation.root.id)) ||
              openThreads.has(conversation.root.id) ||
              phone.holds(conversation.root.id) ||
              heldCardReplies.some((held) => held.request.replyTo?.id === conversation.root.id)))
      ),
    [actionFailures, filter, heldCardReplies, openThreads, phone.holds, reached]
  );
  const [drawnFocus, setDrawnFocus] = useState<string>();
  const unreadCount = shown.filter((conversation) => isUnread(conversation.at, unreadFrom)).length;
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
  const [threadSheet, setThreadSheet] = useState<HTMLElement | null>(null);
  const threadComposerClosed = useRef(false);
  const phoneThreadBack = useRef<HTMLButtonElement>(null);
  const phoneThreadList = useRef<HTMLOListElement>(null);
  const threadComposerLeft = useFocusHandOff(() => {
    if (threadSheet === null) return undefined;
    const reply = firstFocusableIn(threadSheet, (control) =>
      control.hasAttribute("data-comment-reply")
    );
    if (reply !== undefined) return reply;
    const back = phoneThreadBack.current;
    if (back !== null && back.getAttribute("aria-disabled") !== "true") return back;
    return phoneThreadList.current;
  }, threadComposerClosed);
  const [ownSendCount, setOwnSendCount] = useState(0);
  const [replyTo, setReplyTo, replyKept] = useHeldReplyTo(sendKey);
  const footerReply = documentQuote.active ? null : replyTo;
  const beginReply = (target: ReplyTarget): boolean => {
    if (sendingNow()) return false;
    documentQuote.end();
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
  const newestShown = loading ? undefined : shown.at(0);
  const latestItemSeq = newestShown === undefined ? undefined : Date.parse(newestShown.at);
  const commentsFailure = commentsRead.line;
  const failures = [asksRead, messagesRead, handoffsRead].flatMap(({ line }) => line ?? []);
  const olderLeft = drawnComments?.pages.at(-1)?.remaining ?? 0;
  const [turnList, setTurnList] = useState<HTMLElement | null>(null);
  const turnScroller = useMemo<RefObject<HTMLElement | null>>(
    () => ({
      get current() {
        return turnList === null ? null : whatScrolls(turnList);
      },
    }),
    [turnList]
  );
  const nearCards = useNearCards(turnList, { attribute: "data-turn", root: null });
  const follow = useFollowLatest({
    enabled: visible,
    latestItemSeq,
    turnList,
    onFirstPlacement,
    ownSendCount,
  });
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
  const jumpShown =
    !loading &&
    visible &&
    phoneThread === undefined &&
    !follow.atTop &&
    !follow.newestCardOnScreen &&
    shown.length > 0;
  const jumpRef = useRef<HTMLDivElement>(null);
  useFootInset(jumpRef, jumpShown, "top");
  useFloatEdges(jumpRef, jumpShown);
  const jumpLeft = useFocusHandOff(() => {
    const newest = turnList?.querySelector<HTMLElement>(NEWEST_TURN_SELECTOR) ?? turnList;
    return newest !== null && focusLost() ? ownStopOf(newest) : null;
  });
  const jumpPlace = useCallback(
    (element: HTMLDivElement | null) => {
      jumpRef.current = element;
      const left = jumpLeft(element);
      return () => {
        jumpRef.current = null;
        left?.();
      };
    },
    [jumpLeft]
  );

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
      handoffs.isSuccess &&
      handoffs.fetchStatus === "idle" &&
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
        queryClient.getQueryState(["asks", issueKey, "thread"])?.dataUpdatedAt,
      viewerLogin,
    }),
    [actions, composerSending, isClosed, issueArtifacts, issueKey, queryClient, viewerLogin]
  );
  const turnProps = (item: Conversation): ConversationTurnProps => {
    const current = item.id === focus?.id;
    const comment = item.kind === "comment" ? item : undefined;
    return {
      actionFailure: comment === undefined ? undefined : actionFailures.get(comment.root.id),
      current,
      currentReplyId: current ? focus?.replyId : undefined,
      editingCommentId: comment === undefined ? undefined : editingIn.get(comment.root.id),
      expanded: comment !== undefined && openThreads.has(comment.root.id),
      hideReplyComposer:
        comment !== undefined &&
        footerReply?.parentKind === "comment" &&
        footerReply.id === comment.root.id,
      isPhoneViewport,
      issueKey,
      item,
      pendingAction:
        comment === undefined ? undefined : commentActions.pendingActions.get(comment.root.id),
      pinned: isPinnedConversation(issueState.dismissed ?? [], item.id),
      register: item.id === newestId && phoneThread === undefined ? registerNewest : undefined,
      sendKey,
      shared,
    };
  };

  return (
    <TabValuesContext.Provider value={tabValues}>
      <TabAgents deliveryTargets={deliveryTargets} store={tabValues} visible={visible} />
      {loading ? (
        <p className={textMutedOnCanvas}>Loading conversation…</p>
      ) : (
        <ViewportAnchor
          as="section"
          // biome-ignore lint/plugin/literal-style: room for the composer and the button that stay over the end of the list
          className="flex min-h-[60dvh] flex-col gap-3 pb-56 sm:pb-16 xl:pb-0"
          enabled={() => visible && phoneThread === undefined && !follow.pinnedToTop()}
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
              intake={documentQuote.active ? undefined : phone.dockedIntake}
              key={documentQuote.active ? "document-comment" : "issue-comment"}
              listed={listed}
              mutationKey={documentQuote.active ? documentQuote.key : sendKey}
              notice={parkedNotice}
              onCancelReply={() => setReplyTo(null)}
              onClose={() => {
                if (documentQuote.active) documentQuote.end();
                else setReplyTo(null);
              }}
              onSent={() => {
                if (!documentQuote.active) setReplyTo(null);
                setOwnSendCount((count) => count + 1);
              }}
              owner={{ issueKey, kind: "issue" }}
              quoteVisible={visible && phoneThread === undefined}
              replyKept={!documentQuote.active && replyKept}
              replyParent={replyParentOf(footerReply, commentRows, messages.data ?? [])}
              replyTo={footerReply}
            />
          </div>
          {}
          <div className="flex items-center justify-end">
            <SegmentedControl
              label="Conversations"
              onChange={setFilter}
              parts={FILTERS}
              value={filter}
            />
          </div>
          {}
          {jumpShown ? (
            <div
              className="fixed right-[var(--column-end,1.5rem)] bottom-[max(var(--foot-floor),calc(var(--foot-layer-inset,0px)_+_1rem))] z-(--layer-page-bar) [--foot-floor:5rem] sm:[--foot-floor:9rem] xl:[--foot-floor:6rem]"
              ref={jumpPlace}
            >
              <JumpToLatest fresh={unreadCount} jump={follow.jumpToLatest} />
            </div>
          ) : null}
          {}
          {phoneThread === undefined ? commentsFailure : null}
          {failures}
          <ol
            ref={setTurnList}
            aria-hidden={phoneThread === undefined ? undefined : true}
            aria-label="Conversation turns"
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
          {}
          {commentsRead.refused ? null : isFetchNextPageError ? (
            <p className={`text-sm ${dangerText}`} role="alert">
              Could not load {olderLeft} older comment {olderLeft === 1 ? "thread" : "threads"}.
            </p>
          ) : hasNextPage ? (
            <p className={`text-sm ${textMutedOnCanvas}`} role="status">
              Loading older comments…
            </p>
          ) : null}
          {}
          {phoneThread === undefined && phone.replyTo === null ? null : (
            <AppDialog
              keepMounted
              label="Thread"
              onClose={phone.leave}
              open={phoneThread !== undefined}
              placement="full"
              popupRef={setThreadSheet}
              {...{ [PHONE_THREAD_ATTRIBUTE]: "" }}
            >
              <header className={`flex items-center border-b px-1 py-3 ${borderDefault}`}>
                <div className="flex min-h-11 items-center">
                  <Button
                    onClick={phone.leave}
                    pending={phone.cardReplySending}
                    ref={phoneThreadBack}
                    variant="ghost"
                  >
                    Back
                  </Button>
                </div>
              </header>
              {phoneThread === undefined || commentsFailure === null ? null : (
                <div className="px-4 pt-4">{commentsFailure}</div>
              )}
              {phoneThread === undefined ? null : (
                <ol
                  // biome-ignore lint/plugin/literal-style: room for the reply box that stays over the end of the list
                  className="min-h-0 flex-1 overflow-y-auto px-4 pb-32"
                  ref={phoneThreadList}
                  tabIndex={-1}
                >
                  <CommentTurn
                    actionFailure={actionFailures.get(phoneThread.root.id)}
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
                    pendingAction={commentActions.pendingActions.get(phoneThread.root.id)}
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
            </AppDialog>
          )}
          {}
          {shown.length === 0 &&
          commentsFailure === null &&
          failures.length === 0 &&
          !handoffs.isPending &&
          !hasNextPage ? (
            <p className={textMutedOnCanvas} {...{ elementtiming: "issue-panel-empty" }}>
              No conversations yet.
            </p>
          ) : null}
        </ViewportAnchor>
      )}
    </TabValuesContext.Provider>
  );
});
