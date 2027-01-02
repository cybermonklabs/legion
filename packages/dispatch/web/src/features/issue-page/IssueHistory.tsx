import type { IssueDetails, UserState } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import {
  hashKey,
  type QueryKey,
  replaceEqualDeep,
  type UseQueryResult,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import { type RowAnswer, useCachedReads, useReadState, useRowAnswer } from "../../api/page-error";
import {
  handoffsQuery,
  issueAsksQuery,
  issueQuery,
  issueResultsQuery,
  issueStepsQuery,
} from "../../api/queries";
import { answerAfterGap } from "../../api/query-refresh";
import { LoadingLine } from "../../components/LoadingLine";
import { useErrorControl } from "../../components/PageError";
import { abortOnReaderAct } from "../../components/reader-acts";
import { useLeavingWatch, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { compareTimestamps } from "../../lib/timestamps";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { dateKey } from "../activity/activity-model";
import { useReadAgainFocus } from "../doc/read-again-focus";
import { nearestScroll } from "../doc/readers-place";
import { writePin } from "../issue/pin-write";
import { eventItemId, isPinnedEvent, stateForIssue } from "../issue/pins";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import { EVENT_FRESH } from "../refs/reference-queries";
import { standsFailed } from "../refs/reference-target";
import { ENTRY_CONTROLS, focusIsLoose, focusOnDocument } from "../shell/roving";
import { ViewportAnchor } from "../shell/ViewportAnchor";
import { overlaps } from "../shell/viewport-watch";
import { useStepsCatchUp } from "../steps/steps-catch-up";
import { issueAsks } from "./agents-only";
import { DetailsErrorLine, retryRead } from "./details-error";
import { ShowMoreWords } from "./details-leaves";
import type { HandoffFold } from "./HistoryHandoff";
import { useHandoffBodies } from "./handoff-band";
import { Entry, runKeys } from "./history-entries";
import {
  type AddressedHistory,
  type AddressedTurn,
  useHistoryLanding,
  useHistoryLandings,
} from "./history-landing";
import { historyLogKey, issueUnreadBoundaryQuery } from "./history-log";
import {
  addressedPlace,
  buildHistory,
  HISTORY_EXCLUDED_TYPES,
  HISTORY_PAGE,
  historyBlocks,
  historyDownTo,
  placeUnder,
  turnPlace,
} from "./history-model";
import { comparePlaces, type HistoryPlace } from "./history-place";
import { HistoryTasks } from "./history-tasks";
import { useOutlineWriter } from "./outline-writer";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, EMPTY_STATE_LINES, STATE_LINES } from "./page-words";
import { scrollingAncestor } from "./scroll-box";
import { issueCommentsQuery, issueMessagesQuery } from "./useIssueTree";

const PAGE = 200;

const DAY_LINE = `py-[5px] text-xs leading-[18px] font-semibold ${pageMutedText}`;

function HistoryReadLine({
  failed,
  heading,
  notRefreshed,
  queryKey,
  read,
  unread,
}: {
  failed: boolean;
  heading: RefObject<HTMLElement | null>;
  notRefreshed: string;
  queryKey: QueryKey;
  read: RowAnswer<UseQueryResult<unknown>>;
  unread: string;
}): ReactNode {
  const handOff = useRetryHandOff(() => heading.current);
  const control = useErrorControl(useCachedReads([hashKey(queryKey)]));
  const neverRead = standsFailed(read);
  if (!neverRead && !failed) return null;
  return (
    <DetailsErrorLine
      error={read.error}
      errorControl={control}
      failure={read.errorUpdateCount}
      message={neverRead ? unread : notRefreshed}
      onRetry={retryRead(read)}
      {...handOff}
      retrying={read.fetchStatus !== "idle"}
    />
  );
}

export function IssueHistory({
  activityFollowing,
  addressed,
  fold,
  issue,
  item,
  open,
  state,
  visitMark,
}: {
  activityFollowing: string | undefined;
  addressed: AddressedHistory | undefined;
  fold: HandoffFold;
  issue: IssueDetails;
  item: AddressedTurn | undefined;
  open: boolean;
  state: UserState | undefined;
  visitMark: number;
}): ReactNode {
  const issueKey = issue.key;
  const queryClient = useQueryClient();
  const logQuery = useInfiniteQuery({
    initialPageParam: null as number | null,
    queryKey: historyLogKey(issueKey),
    queryFn: ({ pageParam, signal }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null
          ? { exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE, order: "desc" }
          : { before: pageParam, exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE },
        signal
      ),
    getNextPageParam: (page) => (page.length >= PAGE ? page.at(-1)?.seq : undefined),
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
  const logRead = useReadState(historyLogKey(issueKey));
  const log = useRowAnswer(historyLogKey(issueKey), logQuery);
  const issueFailure = useReadState(issueQuery(issueKey, true).queryKey).error;
  const unreadBoundary = useQuery({
    ...issueUnreadBoundaryQuery(issueKey, visitMark),
    enabled: visitMark > 0 && issue.last_seq > visitMark,
  });
  const unreadFrom = unreadBoundary.data?.[0]?.created_at;
  const commentsQuery = issueCommentsQuery(issueKey);
  const comments = useRowAnswer(
    commentsQuery.queryKey,
    useQuery({ ...commentsQuery, staleTime: Number.POSITIVE_INFINITY })
  );
  const commentsFailed = useReadState(commentsQuery.queryKey).error !== undefined;
  const messagesQuery = issueMessagesQuery(issueKey);
  const messages = useRowAnswer(
    messagesQuery.queryKey,
    useQuery({ ...messagesQuery, staleTime: Number.POSITIVE_INFINITY })
  );
  const messagesFailed = useReadState(messagesQuery.queryKey).error !== undefined;
  const asksQuery = issueAsksQuery(issueKey);
  const asks = useRowAnswer(
    asksQuery.queryKey,
    useQuery({ ...asksQuery, staleTime: Number.POSITIVE_INFINITY })
  );
  const asksFailed = useReadState(asksQuery.queryKey).error !== undefined;
  const runsQuery = issueStepsQuery(issueKey);
  const runs = useQuery({ ...runsQuery, enabled: false, retry: false });
  const runsFailed = useReadState(runsQuery.queryKey).error !== undefined;
  const readableConversations = useMemo(
    () => new Set(runs.data?.conversation_sessions ?? []),
    [runs.data?.conversation_sessions]
  );
  useStepsCatchUp(issueKey, open, "catch-up");
  const bodies = useHandoffBodies(issueKey, open);
  const handoffsRead = handoffsQuery(issueKey);
  const handoffs = useQuery(handoffsRead);
  const handoffsFailed = useReadState(handoffsRead.queryKey).error !== undefined;
  const issueState = stateForIssue(state, issueKey);
  const events = useMemo(() => log.data?.pages.flat() ?? [], [log.data]);
  const refusesCheck = events.some(
    (event) => event.type === "block.invalid" && event.payload.block_type === "check"
  );
  const resultsQuery = issueResultsQuery(issueKey);
  const results = useRowAnswer(
    resultsQuery.queryKey,
    useQuery({ ...resultsQuery, ...EVENT_FRESH, enabled: refusesCheck })
  );
  const older = log.hasNextPage;
  const loadedFrom = useMemo(
    () =>
      older
        ? events.reduce<(typeof events)[number] | undefined>(
            (oldest, event) => (oldest === undefined || event.seq < oldest.seq ? event : oldest),
            undefined
          )?.created_at
        : undefined,
    [events, older]
  );
  const [kept, setKept] = useState<AddressedHistory | undefined>(undefined);
  if (addressed !== undefined && kept?.following !== addressed.following) setKept(addressed);
  const today = dateKey(new Date().toISOString());
  const days = useMemo(() => {
    const everyAsk = issueAsks(issue.open_asks, asks.data);
    const answered = asks.data !== undefined && (!refusesCheck || results.data !== undefined);
    return buildHistory({
      artifacts: issue.artifacts ?? [],
      asks: everyAsk,
      blocks: answered ? historyBlocks(issueKey, everyAsk, results.data?.checks ?? []) : undefined,
      comments: comments.data,
      events,
      handoffs: handoffs.data,
      issueCreatedAt: issue.created_at,
      lastReadSeq: visitMark,
      ...(kept === undefined ? {} : { addressed: kept }),
      ...(loadedFrom === undefined ? {} : { loadedFrom }),
      messages: messages.data,
      runs: runs.data,
      today,
      ...(unreadFrom === undefined ? {} : { unreadFrom }),
    });
  }, [
    asks.data,
    comments.data,
    events,
    handoffs.data,
    issue.artifacts,
    issue.created_at,
    issue.open_asks,
    issueKey,
    kept,
    loadedFrom,
    messages.data,
    refusesCheck,
    results.data,
    runs.data,
    today,
    unreadFrom,
    visitMark,
  ]);
  const runKeyOfUpload = useRef(new Map<number, string>());
  const drawnIds = useMemo(() => runKeys(days, runKeyOfUpload.current), [days]);
  const [end, setEnd] = useState<HistoryPlace | undefined>(undefined);
  const firstEnd = useMemo(() => placeUnder(days, undefined, HISTORY_PAGE), [days]);
  const shownEnd = end ?? firstEnd;
  const timelineAnswered =
    (runs.data !== undefined || runs.errorUpdateCount > 0) &&
    (handoffs.data !== undefined || handoffs.errorUpdateCount > 0);
  const settled =
    log.data !== undefined &&
    comments.status !== "pending" &&
    messages.status !== "pending" &&
    asks.status !== "pending" &&
    timelineAnswered;
  const [asked, setAsked] = useState(false);
  const itemId = item?.id;
  const itemPlace = useMemo(
    () => (itemId === undefined ? undefined : turnPlace(days, itemId)),
    [days, itemId]
  );
  const keptPlace = useMemo(
    () => (kept === undefined ? undefined : addressedPlace(days, kept)),
    [days, kept]
  );
  const keptBeyond =
    keptPlace !== undefined &&
    loadedFrom !== undefined &&
    compareTimestamps(keptPlace.at, loadedFrom) < 0;
  const writer = useOutlineWriter();
  const landing = writer?.landing?.in === "history" ? writer.landing : undefined;
  const reopenedFor = landing?.opensDetails === true ? landing.under?.id : undefined;
  const landingPlace = useMemo(
    () => (reopenedFor === undefined ? undefined : turnPlace(days, reopenedFor)),
    [days, reopenedFor]
  );
  const landingUnread = reopenedFor !== undefined && landingPlace === undefined;
  const drawn = useMemo(() => historyDownTo(days, shownEnd), [days, shownEnd]);
  const pressReads = older && drawn.left <= HISTORY_PAGE;
  const short = asked ? pressReads : end === undefined && older && drawn.left === 0 && !keptBeyond;
  const [heldFailure, setHeldFailure] = useState<{
    error: Error | null;
    failure: number;
    pages: number;
  }>();
  const pagesHeld = log.data?.pages.length ?? 0;
  const pageFailure =
    log.isFetchNextPageError && !log.isFetchingNextPage
      ? heldFailure?.failure === log.errorUpdateCount && heldFailure.pages === pagesHeld
        ? heldFailure
        : { error: log.error, failure: log.errorUpdateCount, pages: pagesHeld }
      : heldFailure !== undefined && log.hasNextPage && pagesHeld <= heldFailure.pages
        ? heldFailure
        : undefined;
  if (pageFailure !== heldFailure) setHeldFailure(pageFailure);
  const nextPageFailed = pageFailure !== undefined;
  const moreReads = pressReads && !nextPageFailed;
  const readFailed = log.isError || nextPageFailed;
  const stopped = (nextPageFailed && !log.isFetchingNextPage) || (log.isError && !log.isFetching);
  const firstFill = end === undefined && !asked && short && !stopped;
  const [pagesBefore, setPagesBefore] = useState(0);
  const refilling =
    pagesBefore > pagesHeld &&
    log.isFetched &&
    (log.data === undefined || (log.hasNextPage && !readFailed));
  if (log.data !== undefined && !refilling && pagesHeld !== pagesBefore) {
    setPagesBefore(pagesHeld);
  }
  const listDrawn = log.data !== undefined && !firstFill && !refilling && timelineAnswered;
  const pressWaits = asked && !stopped;
  const reach = [itemPlace, settled ? keptPlace : undefined, landingPlace].find(
    (place) => place !== undefined && (shownEnd === undefined || comparePlaces(place, shownEnd) < 0)
  );
  let nextEnd = end;
  if (asked && !short) {
    setAsked(false);
    nextEnd = placeUnder(days, shownEnd, HISTORY_PAGE);
  } else if (reach !== undefined) {
    nextEnd = reach;
  } else if (end === undefined && settled && (!short || stopped)) {
    nextEnd = shownEnd;
  }
  if (nextEnd !== end) setEnd(nextEnd);
  const seeksThread =
    ((item !== undefined && itemPlace === undefined) || landingUnread) &&
    comments.data !== undefined &&
    messages.data !== undefined &&
    log.hasNextPage &&
    !log.isFetching &&
    !readFailed;
  const olderRead = useRef<Promise<unknown> | null>(null);
  const [, setOlderReadsEnded] = useState(0);
  const readOlderPage = () => {
    if (olderRead.current !== null) return;
    olderRead.current = log.fetchNextPage().finally(() => {
      olderRead.current = null;
      setOlderReadsEnded((ended) => ended + 1);
    });
  };
  const readsOn =
    seeksThread ||
    (short && settled && !log.isFetching && !readFailed) ||
    (refilling && log.data !== undefined && !log.isFetching);
  useEffect(() => {
    if (readsOn) readOlderPage();
  });
  const togglePin = (eventId: number) =>
    writePin(queryClient, issueKey, (dismissed) => ({
      id: eventItemId({ id: eventId }),
      op: isPinnedEvent(dismissed, eventId) ? "unpin" : "pin",
    }));
  const anchor = useRef<ViewportAnchor>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const addressedHandoff = addressed?.kind === "handoff" ? addressed : undefined;
  const addressedHere = addressed === undefined ? undefined : keptPlace;
  const landed = useHistoryLandings({
    activityFollowing,
    addressed,
    addressedEntry: addressedHere?.id,
    anchor,
    heading,
    item,
    listDrawn,
  });
  useEffect(() => {
    if (listDrawn && landed()) {
      bodies.band.landed(
        addressedHandoff !== undefined && addressedHere !== undefined
          ? addressedHandoff.id
          : undefined
      );
    }
  });
  const anchorRoot = useRef<HTMLElement | null>(null);
  const [scroller] = useState(() => scrollerOf(anchorRoot));
  useLayoutEffect(() => {
    if (listDrawn) return () => bodies.band.stop();
  }, [bodies.band, listDrawn]);
  useLayoutEffect(() => {
    if (listDrawn) bodies.band.observeIn(scroller.current);
  });
  const holdsPlace = () => {
    const active = document.activeElement;
    const box = scroller.current;
    return (
      box === null ||
      active === null ||
      !box.contains(active) ||
      anchorRoot.current?.closest("section")?.contains(active) === true
    );
  };
  const pressed = useLeavingWatch<
    | {
        readonly before: HeldParts;
        readonly control: Element;
        readonly kind: "more";
        readonly reads: boolean;
      }
    | { readonly control: Element; readonly kind: "retry" }
  >();
  const more = useRef<HTMLButtonElement>(null);
  const failure = useRef<HTMLDivElement>(null);
  const historyBox = useRef<HTMLElement>(null);
  const controlsOfList = () => [
    ...(anchorRoot.current?.querySelectorAll<HTMLElement>(ENTRY_CONTROLS) ?? []),
  ];
  const entriesOfList = () => [
    ...(anchorRoot.current?.querySelectorAll<HTMLElement>(
      `[data-history-day] > ol > [${HISTORY_ENTRY_ATTRIBUTE}]`
    ) ?? []),
  ];
  const heldParts = (): HeldParts => ({
    controls: new Set(controlsOfList()),
    entries: new Set(entriesOfList()),
  });
  const keeping = useRef(false);
  const keepEntryBeside = (control: "above" | "under") => {
    const entries = anchorRoot.current?.querySelectorAll<HTMLElement>(
      `[${HISTORY_ENTRY_ATTRIBUTE}]`
    );
    keeping.current = true;
    anchor.current?.keepRow(
      entries === undefined ? null : entries.item(control === "under" ? entries.length - 1 : 0)
    );
  };
  const focusKept = useRef<AbortController | null>(null);
  useEffect(() => () => focusKept.current?.abort(), []);
  const bringIntoBox = (element: HTMLElement) => {
    const box = scroller.current;
    if (box === null) return;
    const by = nearestScroll(element.getBoundingClientRect(), box.getBoundingClientRect());
    if (by !== 0) anchor.current?.scrollBox(by);
  };
  const handTo = (element: HTMLElement) => {
    focusKept.current?.abort();
    focusKept.current = null;
    bringIntoBox(element);
    element.focus({ preventScroll: true });
    const box = scroller.current;
    if (box !== null) {
      focusKept.current = keepFocusedInView(
        element,
        box,
        (by) => anchor.current?.scrollBox(by),
        handTo
      );
    }
  };
  const logFailed = standsFailed(log);
  const logControl = useErrorControl(useCachedReads([hashKey(historyLogKey(issueKey))]));
  const gapAnswers = [historyLogKey(issueKey), runsQuery.queryKey, handoffsRead.queryKey].map(
    (queryKey) => answerAfterGap(queryClient, queryKey)
  );
  const listFocus = useReadAgainFocus({
    attribute: HISTORY_ENTRY_ATTRIBUTE,
    gapAnswers,
    holder: heading,
    land: handTo,
    readingAgain: !listDrawn && (!logFailed || gapAnswers[0] !== undefined),
    rows: anchorRoot,
  });
  useLayoutEffect(() => {
    const press = pressed.held();
    const reads = press?.kind === "retry" || press?.reads === true;
    if (press === undefined || (reads && (log.isFetching || pressWaits))) return;
    pressed.take();
    const active = document.activeElement;
    const loose = focusIsLoose(historyBox.current);
    const onPressedAfterRead = active === press.control && !(reads && readFailed);
    if (!loose && !onPressedAfterRead) return;
    if (press.kind === "retry") {
      const retried = failure.current?.querySelector("button") ?? heading.current;
      if (retried !== null) handTo(retried);
      return;
    }
    const { controls, entries } = press.before;
    const lastBefore = [...controls].filter((control) => control.isConnected).at(-1);
    const isBelow = (element: HTMLElement) =>
      lastBefore === undefined ||
      (lastBefore.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    const firstAdded = entriesOfList().find((entry) => !entries.has(entry) && isBelow(entry));
    const first = firstAdded?.querySelector<HTMLElement>(ENTRY_CONTROLS) ?? firstAdded;
    if (first != null) {
      handTo(first);
      return;
    }
    const added = controlsOfList().filter((control) => !controls.has(control));
    const view = scroller.current?.getBoundingClientRect() ?? {
      bottom: window.innerHeight,
      top: 0,
    };
    const inView = (control: HTMLElement) => {
      const at = control.getBoundingClientRect();
      return at.height > 0 && at.top >= view.top && at.bottom <= view.bottom;
    };
    const target =
      added.find((control) => isBelow(control) && inView(control)) ??
      added.find(inView) ??
      added.find(isBelow) ??
      added[0] ??
      more.current ??
      lastBefore ??
      heading.current;
    if (target !== null) handTo(target);
  });
  useLayoutEffect(() => {
    if (!keeping.current || log.isFetching || pressWaits) return;
    keeping.current = false;
    anchor.current?.keepRow(null);
  });
  useHistoryLanding({
    bringIntoBox: (element) => {
      if (landing?.mayFocus?.() !== false) bringIntoBox(element);
    },
    days,
    endLanding: writer?.landed,
    handTo: (element) => {
      if (landing?.mayFocus?.() !== false) handTo(element);
    },
    landing,
    list: anchorRoot,
    open,
    readsOnForThread: landingUnread && log.hasNextPage && !readFailed,
  });
  const parts = [
    {
      failed: commentsFailed,
      notRefreshed: STATE_LINES.comments_not_refreshed,
      queryKey: commentsQuery.queryKey,
      read: comments,
      unread: STATE_LINES.comments_unreadable,
    },
    {
      failed: messagesFailed,
      notRefreshed: STATE_LINES.messages_not_refreshed,
      queryKey: messagesQuery.queryKey,
      read: messages,
      unread: STATE_LINES.messages_unreadable,
    },
    {
      failed: asksFailed,
      notRefreshed: STATE_LINES.asks_not_refreshed,
      queryKey: asksQuery.queryKey,
      read: asks,
      unread: STATE_LINES.asks_unreadable,
    },
    {
      failed: runsFailed,
      notRefreshed: ANSWER_LINES.steps_not_refreshed,
      queryKey: runsQuery.queryKey,
      read: runs,
      unread: ANSWER_LINES.steps_unreadable,
    },
    {
      failed: handoffsFailed,
      notRefreshed: ANSWER_LINES.handoffs_not_refreshed,
      queryKey: handoffsRead.queryKey,
      read: handoffs,
      unread: ANSWER_LINES.handoffs_unreadable,
    },
  ];
  const notRefreshed =
    !logFailed && !nextPageFailed && logRead.error !== undefined && issueFailure === undefined;
  const failed =
    logFailed || nextPageFailed || notRefreshed ? (
      <div ref={failure} {...listFocus}>
        <DetailsErrorLine
          error={(pageFailure ?? log).error}
          errorControl={logControl}
          failure={pageFailure?.failure ?? log.errorUpdateCount}
          message={
            notRefreshed ? ANSWER_LINES.history_not_refreshed : ANSWER_LINES.history_unreadable
          }
          onRetry={() => {
            const active = document.activeElement;
            if (
              active !== null &&
              failure.current?.contains(active) === true &&
              pressed.held()?.control !== active
            ) {
              pressed.start(
                nextPageFailed
                  ? { before: heldParts(), control: active, kind: "more", reads: true }
                  : { control: active, kind: "retry" },
                (node) => active.contains(node)
              );
            }
            keepEntryBeside(nextPageFailed ? "under" : "above");
            if (nextPageFailed) {
              setAsked(true);
              readOlderPage();
            } else void retryRead(log)();
          }}
          retrying={
            nextPageFailed ? log.isFetchingNextPage || log.isPaused : log.fetchStatus !== "idle"
          }
        />
      </div>
    ) : null;
  const readsPage = short && !stopped;

  return (
    <section
      aria-label={CONTROL_LABELS.history}
      className="flex min-w-0 flex-col gap-1 outline-none"
      data-testid="issue-history"
      ref={historyBox}
      tabIndex={-1}
    >
      <h2
        className={`text-sm font-semibold outline-none ${pageInkText}`}
        ref={heading}
        tabIndex={-1}
        {...pageChrome}
      >
        {CONTROL_LABELS.history}
      </h2>
      {nextPageFailed ? null : failed}
      {parts.map((part) => (
        <HistoryReadLine {...part} heading={heading} key={part.unread} />
      ))}
      <HistoryTasks handoffId={addressedHandoff?.id} handoffs={handoffs.data} runs={runs.data} />
      {!listDrawn && !logFailed ? (
        <LoadingLine className="text-xs" tone="quiet" {...pageChrome}>
          {ANSWER_LINES.loading_history}
        </LoadingLine>
      ) : listDrawn ? (
        <ViewportAnchor
          enabled={holdsPlace}
          item={HISTORY_ENTRY_ATTRIBUTE}
          ownsScrollAnchoring
          ref={anchor}
          rootRef={anchorRoot}
          scroller={scroller}
        >
          <ol
            aria-label={CONTROL_LABELS.history_list}
            className="flex min-w-0 flex-col gap-1"
            {...listFocus}
            {...authorText}
          >
            {drawn.days.map((day) => (
              <li className="flex min-w-0 flex-col" data-history-day={day.date} key={day.date}>
                <p className={DAY_LINE}>{day.label}</p>
                <ol className="flex min-w-0 flex-col">
                  {day.entries.map((entry) => {
                    const drawnId = drawnIds.get(entry.id) ?? entry.id;
                    return (
                      <Entry
                        addressed={addressedHandoff === undefined ? undefined : addressedHere?.id}
                        bodies={bodies.value}
                        drawnId={drawnId}
                        fold={fold}
                        entry={entry}
                        issueKey={issueKey}
                        item={item?.id}
                        key={drawnId}
                        onPin={togglePin}
                        pinned={(id) => isPinnedEvent(issueState.dismissed ?? [], id)}
                        readableConversations={readableConversations}
                      />
                    );
                  })}
                </ol>
              </li>
            ))}
          </ol>
        </ViewportAnchor>
      ) : null}
      {listDrawn && days.length === 0 && !log.hasNextPage ? (
        <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.no_activity}
        </p>
      ) : null}
      {nextPageFailed ? failed : null}
      {listDrawn && (drawn.left > 0 || (log.hasNextPage && !nextPageFailed)) ? (
        <div className="flex self-start" {...listFocus}>
          <Button
            data-acts-at-once={undefined}
            onClick={(event) => {
              const control = event.currentTarget;
              if (document.activeElement === control && pressed.held()?.control !== control) {
                pressed.start(
                  { before: heldParts(), control, kind: "more", reads: moreReads },
                  (node) => control.contains(node)
                );
              }
              keepEntryBeside("under");
              setAsked(moreReads);
              if (moreReads) readOlderPage();
              else {
                setEnd((held) => placeUnder(days, held ?? shownEnd, HISTORY_PAGE));
              }
            }}
            pending={readsPage}
            presentation="show-more"
            ref={more}
            variant="inline"
            {...pageChrome}
          >
            {readsPage ? (
              ANSWER_LINES.loading_older
            ) : (
              <ShowMoreWords>
                <span data-history-left="" {...authorText}>
                  {log.hasNextPage ? `${drawn.left}+` : drawn.left}
                </span>
              </ShowMoreWords>
            )}
          </Button>
        </div>
      ) : null}
    </section>
  );
}

function scrollerOf(list: RefObject<HTMLElement | null>): RefObject<HTMLElement | null> {
  return {
    get current() {
      return scrollingAncestor(list.current);
    },
  };
}

interface HeldParts {
  readonly controls: ReadonlySet<HTMLElement>;
  readonly entries: ReadonlySet<HTMLElement>;
}

function keepFocusedInView(
  element: HTMLElement,
  box: HTMLElement,
  moveBy: (by: number) => void,
  handOn: (control: HTMLElement) => void
): AbortController {
  const kept = abortOnReaderAct();
  const entry = element.closest<HTMLElement>(`[${HISTORY_ENTRY_ATTRIBUTE}]`);
  const left = () => {
    if (kept.signal.aborted) return;
    kept.abort();
    if (!element.isConnected || element.matches(ENTRY_CONTROLS) || !focusOnDocument()) return;
    const control = entry?.querySelector<HTMLElement>(ENTRY_CONTROLS);
    if (control != null) handOn(control);
  };
  const sizes = new ResizeObserver(() => {
    if (document.activeElement !== element) {
      left();
      return;
    }
    const at = element.getBoundingClientRect();
    const view = box.getBoundingClientRect();
    if (at.height > view.height || !overlaps(at, view)) return;
    const by = nearestScroll(at, view);
    if (by !== 0) moveBy(by);
  });
  kept.signal.addEventListener("abort", () => sizes.disconnect());
  sizes.observe(entry ?? element);
  element.addEventListener("focusout", () => queueMicrotask(left), { signal: kept.signal });
  return kept;
}
