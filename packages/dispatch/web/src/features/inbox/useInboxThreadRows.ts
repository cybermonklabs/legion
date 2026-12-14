import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryState,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from "react";

import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAgreementsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { standsFailed } from "../../api/read-failure";
import { readInBackground } from "../../api/read-purpose";
import { useKeptReadError, useReadRetries } from "../../api/read-retry";
import type { MyAgreementRow, MyReplyRow } from "../../api/types";
import { isHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import { doneRows } from "./done";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

/** The Inbox read's answer where it holds no thread, which the route sends as `rows: null`: one
 *  array, so the motion hold is handed the same one on every render. */
const NO_THREADS: readonly MyReplyRow[] = [];
const NO_ROWS: readonly InboxListRow[] = [];
/** A failed read can be mounted after a background retry cleared its last observer's error. */
const UNKNOWN_READ_ERROR = new Error("network error");

/** Done's Agree marks as its reads of them answered: the reader's own marks, by the event id of
 *  the answer each endorses - a mark written through a personal token (`through_token`) is the
 *  agent's, so it draws no Agreed and leaves Agree unpressed; whether every read that can answer
 *  has (`known`), so a mark the list has not read is never drawn as no mark; and the first
 *  refusal among them. */
export interface DoneMarks {
  readonly byEvent: ReadonlyMap<number, MyAgreementRow>;
  readonly error: Error | undefined;
  readonly known: boolean;
}

/** No Agree mark at all, and nothing left to read: what every view but Done holds, and Done
 *  before its answers read names an ask. One value, so a render that reads none hands its
 *  consumers the same one. */
const NO_MARKS: DoneMarks = { byEvent: new Map(), error: undefined, known: true };

/** Done's marks out of its reads of them (`DoneMarks`): one function for every render, so the
 *  query layer hands back the same value until a read changes. A read that is not asked - a page
 *  with no ask to mark - has nothing to know. */
function marksByAnswer(
  results: readonly {
    readonly data?: { readonly rows?: readonly MyAgreementRow[] | null };
    readonly error: Error | null;
    readonly fetchStatus: string;
  }[]
): DoneMarks {
  if (results.length === 0) return NO_MARKS;
  const byEvent = new Map<number, MyAgreementRow>();
  let error: Error | undefined;
  let known = true;
  for (const result of results) {
    for (const mark of result.data?.rows ?? []) {
      if (mark.through_token === undefined) byEvent.set(mark.answer_event_id, mark);
    }
    if (result.error !== null) error ??= result.error;
    if (result.data === undefined && (result.error !== null || result.fetchStatus !== "idle")) {
      known = false;
    }
  }
  return { byEvent, error, known };
}

/** The thread side of the Inbox: the rows it lists, the mark a write over that list carries, and
 *  the page behind **Show more** where the list is paged. */
export interface InboxThreadRows {
  /** Whether a list hold is still keeping back the latest rows or completed outcome. */
  readonly adopting: boolean;
  /** The read mark of the list read these rows came from, which **Mark all read** and a
   *  **Select all** dismiss both carry. */
  readonly asOf: string | undefined;
  /** Whether `rows` are the answer of the read they come from: false while that read is out, was
   *  refused with no answer before it, or is not asked yet (until the sign-in read answers), so
   *  nothing counted over them stands for a list not read yet. A count over them is drawn only
   *  once that read has answered. In the Dismissed view the read is the pages read so far, which
   *  are the rows the list holds and a filter narrows: it has answered once its first page is in,
   *  and a count counts those pages while **Show more** has more to read. A list narrowed to asks
   *  lists no thread whatever the read says, and a sign-in that is no person is asked for none
   *  once the sign-in read says so, so for either one none is the answer. */
  readonly answered: boolean;
  /** Whether the list draws the completed outcome of its thread read: its rows or refusal have
   *  passed the list holds. A list that reads none - asks only, or a principal that is no person -
   *  is ready without a query. */
  readonly ready: boolean;
  /** Whether the read of the list showing - the Inbox read, or the Dismissed view's paged read -
   *  stands refused: the newest of its fetches to settle failed after its retries, so the list
   *  cannot say which of the reader's threads it holds, and `rows` are what an earlier read
   *  answered (in the Dismissed view, the pages before a refused **Show more**), or none. A write
   *  by hand into the read's answer - a dismiss or **Mark all read**, either one's rollback, a
   *  post's correction - and a cancel that gives up a fetch and puts back an earlier state change
   *  no fetch's outcome and leave the refusal standing, and so does each fetch that starts after
   *  it, until one answers. False where this list reads none: asks only, or a principal that is
   *  no person. */
  readonly refused: boolean;
  readonly rows: readonly InboxListRow[];
  /** The next Done cursor, exposed to automatic paging once its rows are in the list. */
  readonly nextCursor: string | undefined;
  /** Automatically prefetches whichever Done source is behind as a background read. */
  readonly prefetchMore: (() => void) | undefined;
  /** Reads the next page of Done for a person's press, promoting and joining an automatic
   *  next-page read already out. Undefined where neither source has another page. */
  readonly showMore: (() => void) | undefined;
  /** Whether a person waits on the next page, not an automatic prefetch waiting for admission. */
  readonly showingMore: boolean;
  /** In Done, the refusal of its answers read, the dismissed threads standing without the asks
   *  the reader answered; undefined while it has none, and in every other view. */
  readonly answersError: Error | undefined;
  /** In Done, the refusal of its Dismissed read, the answered asks standing without the threads
   *  the reader dismissed; undefined while it has none, and in every other view. */
  readonly dismissedError: Error | undefined;
  /** In Done, the reader's Agree marks on the asks it has loaded, and whether they are all read
   *  (`DoneMarks`); none, all known, in every other view. */
  readonly marks: DoneMarks;
}

/** A completed read's rows and metadata, adopted together so neither a first refusal nor its
 *  replacement can change the list before its rows are drawn. Undefined rows are still unknown,
 *  not an answer of no threads. */
interface ThreadOutcome {
  readonly rows: readonly InboxListRow[] | undefined;
  readonly ready: boolean;
  readonly refused: boolean;
}

/** What picks each thread read out of a client's query cache: the Inbox read, and the Dismissed
 *  view's paged read. */
const THREADS_HASH = hashKey(inboxThreadsQuery().queryKey);
const DISMISSED_HASH = hashKey(dismissedThreadsQuery().queryKey);
const THREAD_READS: readonly string[] = [THREADS_HASH, DISMISSED_HASH];

/**
 * One client's thread reads that stand refused, kept from the outcomes of their fetches as the
 * query cache tells them (`threadRefusalsOf`), with the hooks to tell when one of them changes.
 *
 * It is kept from the cache's events, not read off the query's state, because the query's state
 * is also what a write by hand and a cancel change, and together they can leave no word of a
 * refusal in it though no fetch answered. A write by hand (`setQueryData`: a dismiss, Mark all
 * read, either one's rollback, a post's correction) marks the query a success with no error. One
 * made while a fetch is out is also the state a cancel of that fetch puts back, and that fetch's
 * start had already emptied in it the reason the fetch before failed (`fetchFailureReason`). So
 * where a refused dismiss's rollback lands while a read is out, and the next dismiss gives that
 * read up before it writes, the cancel puts the query back idle as a success with nothing failed.
 */
interface ThreadRefusals {
  /** Told each time a thread read starts or stops standing refused. */
  readonly listeners: Set<() => void>;
  /** The thread reads whose newest fetch to settle was refused after its retries. Keyed by the
   *  query itself, so a read the client drops - a sign-out, garbage collection - takes its
   *  refusal with it. */
  readonly refused: WeakSet<Query>;
}

/** Each client's `ThreadRefusals`, kept by the client, so they go with it, and a second client -
 *  another case's - reads nothing of this one's. */
const threadRefusals = new WeakMap<QueryClient, ThreadRefusals>();

/** Whether a thread read's `state` holds a refusal: a fetched read that holds an error, or holds
 *  no data, which only a refusal leaves. TanStack keeps the `error` status of a query that holds
 *  an answer while its next fetch is out, and puts one that holds none back to `pending`
 *  (`fetchState`). */
function holdsRefusal({ data, dataUpdateCount, errorUpdateCount, status }: QueryState): boolean {
  return errorUpdateCount + dataUpdateCount > 0 && (status === "error" || data === undefined);
}

/**
 * `client`'s `ThreadRefusals`, made on first use with the one cache listener that keeps them,
 * never removed: the client's cache holds it, so it lives as long as the client. Of the cache's
 * updates to a thread read, a fetch refused after its retries (`error`) records the read refused,
 * and a fetch that answered (a `success` the cache does not mark `manual`) records it not. Every
 * other update - a fetch starting, a try that fails before a retry (`failed`), a write by hand (a
 * `manual` success), a cancel putting back an earlier state (`setState`) - is no fetch's outcome
 * and leaves the record as it is. Each read is kept whether its view is showing or not, so a
 * reader who goes back to a view finds its read as its fetches left it. A thread read the cache
 * already holds when the listener is installed is recorded refused where its state holds a
 * refusal (`holdsRefusal`).
 */
function threadRefusalsOf(client: QueryClient): ThreadRefusals {
  const existing = threadRefusals.get(client);
  if (existing !== undefined) return existing;
  const kept: ThreadRefusals = { listeners: new Set(), refused: new WeakSet() };
  threadRefusals.set(client, kept);
  const cache = client.getQueryCache();
  for (const hash of THREAD_READS) {
    const read = cache.get(hash);
    if (read !== undefined && holdsRefusal(read.state)) kept.refused.add(read);
  }
  cache.subscribe((event) => {
    if (event.type !== "updated" || !THREAD_READS.includes(event.query.queryHash)) return;
    const { action, query } = event;
    if (action.type === "error") {
      if (kept.refused.has(query)) return;
      kept.refused.add(query);
    } else if (action.type === "success" && action.manual !== true) {
      if (!kept.refused.delete(query)) return;
    } else {
      return;
    }
    for (const listener of kept.listeners) listener();
  });
  return kept;
}

/**
 * Whether the thread read `hash` stands refused, from its client's `ThreadRefusals`, which this
 * hook's subscription makes in commit, never in render. A read the cache does not hold is not
 * refused. Until a subscription has made them - the first render of the list - the read's own
 * state says it (`holdsRefusal`), as the listener reads a read it finds in the cache.
 *
 * Called before the read's observer, so its subscription comes first in the commit and the cache
 * listener is installed before that observer subscribes and starts the read's fetch: the
 * listener takes every update of the read from that fetch on, and no outcome of a fetch the list
 * starts rests on the reading of the state.
 */
function useFetchRefusal(hash: string): boolean {
  const client = useQueryClient();
  const subscribe = useCallback(
    (onChange: () => void) => {
      const { listeners } = threadRefusalsOf(client);
      listeners.add(onChange);
      return () => {
        listeners.delete(onChange);
      };
    },
    [client]
  );
  const refused = () => {
    const read = client.getQueryCache().get(hash);
    if (read === undefined) return false;
    const kept = threadRefusals.get(client);
    return kept === undefined ? holdsRefusal(read.state) : kept.refused.has(read);
  };
  return useSyncExternalStore(subscribe, refused);
}

/**
 * The reader's own threads as Inbox rows: the unpaged read of their Inbox, or Done - the paged
 * read of what they have dismissed out of it and the paged read of the asks they answered or
 * replied to (`doneRows`), with their Agree marks - and the pointer hold over whichever is showing.
 *
 * A thread stays in the Inbox, read or not, until it is dismissed explicitly or by an own
 * answer, review or decline of its ask. Reading a thread, or replying in it, takes nothing away.
 * The dismissed read answers newest dismissal first, `INBOX_DISMISSED_PAGE` rows at a time,
 * and the answers read newest first, 50 at a time. Scrolling near the end or pressing **Show more**
 * reads whichever is behind.
 */
export function useInboxThreadRows({
  asksOnly,
  keptAt,
  listRef,
  show,
}: {
  /** Whether this list is narrowed to asks (an agent filter, or `?section=needs-you`), which
   *  lists no thread row at all. */
  asksOnly: boolean;
  /** In Done, the place a row whose answer the reader changed from it keeps (`doneRows`). */
  keptAt: ReadonlyMap<string, string>;
  /** The list the pointer travels across, which the motion hold watches. */
  listRef: RefObject<HTMLElement | null>;
  /** Which of the reader's two lists is showing. */
  show: InboxShow;
}): InboxThreadRows {
  const client = useQueryClient();
  const nextPageRead = useReadRetries();
  // Whether each read stands refused, from the outcomes of its fetches: asked before either read's
  // observer, so the cache listener that keeps those outcomes comes first (`useFetchRefusal`).
  const threadsRefused = useFetchRefusal(THREADS_HASH);
  const dismissedRefused = useFetchRefusal(DISMISSED_HASH);
  // The reader's own threads, in one unpaged read. The route needs the `person` scope, which a
  // signed-in browser holds, so the list only asks once the sign-in read says the principal is a
  // user; neither read is made for the view that is not showing.
  const principal = useQuery(whoAmIQuery()).data;
  const human = isHuman(principal);
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: human && !asksOnly && show === "inbox",
  });
  const done = show === "done";
  const dismissedRead = dismissedThreadsQuery();
  const dismissed = useInfiniteQuery({
    ...dismissedRead,
    enabled: human && !asksOnly && done,
  });
  const answersRead = myAnswersQuery();
  const answers = useInfiniteQuery({ ...answersRead, enabled: human && !asksOnly && done });
  const dismissedError = useKeptReadError(dismissed, dismissedRead.queryKey);
  const answersError = useKeptReadError(answers, answersRead.queryKey);
  const dismissedFailed = dismissed.isError || standsFailed(dismissed);
  const answersFailed = answers.isError || standsFailed(answers);
  const pages = dismissed.data?.pages;
  const answerPages = answers.data?.pages;
  // The marks of the asks each page of the answers read holds, one read per page, so a page
  // read later adds one read and refreshes none of the others.
  const marks = useQueries({
    combine: marksByAnswer,
    queries: (done ? (answerPages ?? []) : []).map((page) => {
      const askIds = [...new Set((page.rows ?? []).map((row) => row.ask_id))].sort();
      return { ...myAgreementsQuery(askIds), enabled: human && askIds.length > 0 };
    }),
  });
  // One array per set of pages, and the same array until they change: the motion hold adopts what
  // it is given by identity (`motion-hold.ts`), so a fresh `flatMap` on every render would have it
  // adopt - and so re-render - for ever. The Inbox read above hands over its own `rows`, which the
  // query cache keeps for it. Either is undefined only while it has no answer.
  const paged = useMemo(() => pages?.flatMap((page) => page.rows ?? []), [pages]);
  const answered = useMemo(() => answerPages?.flatMap((page) => page.rows ?? []), [answerPages]);
  // Done waits for both of its reads, but for a refused one: the other's rows stand on their own,
  // and the list says which read failed (`answersError`, `dismissedError`). Two refused reads
  // draw no list, as a refused Inbox read draws none.
  const doneRead = useMemo(() => {
    if (!done) return undefined;
    if (paged === undefined && !dismissedFailed) return undefined;
    if (answered === undefined && !answersFailed) return undefined;
    if (paged === undefined && answered === undefined) return undefined;
    return doneRows({
      answers: answered ?? [],
      dismissed: paged ?? [],
      keptAt,
      more: { answers: answers.hasNextPage, dismissed: dismissed.hasNextPage },
    });
  }, [
    answered,
    answers.hasNextPage,
    answersFailed,
    dismissed.hasNextPage,
    dismissedFailed,
    done,
    keptAt,
    paged,
  ]);
  const inboxRows = useMemo(
    () =>
      threads.data === undefined
        ? undefined
        : (threads.data.rows ?? NO_THREADS).map(
            (thread): InboxListRow => ({ kind: "thread", thread })
          ),
    [threads.data]
  );
  const read = done ? doneRead?.rows : inboxRows;
  const adoptedRows = useMotionHold(read, listRef);
  const reads = human && !asksOnly;
  const readRefused = reads && (done ? dismissedRefused : threadsRefused);
  const fetched = done
    ? (dismissed.isFetched || dismissedFailed) && (answers.isFetched || answersFailed)
    : threads.isFetched;
  const outcome = useMemo<ThreadOutcome | undefined>(
    () =>
      read === undefined && !fetched && !readRefused
        ? undefined
        : { rows: read, ready: fetched, refused: readRefused },
    [read, fetched, readRefused]
  );
  // A refusal and its replacement travel through the same list holds as their rows.
  const committedOutcome = useRef<ThreadOutcome | undefined>(undefined);
  const shownOutcome = useMotionHold(
    read !== adoptedRows ? committedOutcome.current : outcome,
    listRef
  );
  useLayoutEffect(() => {
    committedOutcome.current = shownOutcome;
  }, [shownOutcome]);
  const listed = asksOnly ? NO_ROWS : (shownOutcome?.rows ?? NO_ROWS);
  const behind = doneRead?.behind;
  const more = behind === "answers" ? answers : dismissed;
  const moreKey = behind === "answers" ? answersRead.queryKey : dismissedRead.queryKey;
  return {
    adopting: read !== adoptedRows || outcome !== shownOutcome,
    answered: asksOnly || (principal !== undefined && !human) || shownOutcome?.rows !== undefined,
    answersError: done && answersFailed ? (answersError ?? UNKNOWN_READ_ERROR) : undefined,
    dismissedError: done && dismissedFailed ? (dismissedError ?? UNKNOWN_READ_ERROR) : undefined,
    // Done's dismissed read supplies the snapshot a Move to Inbox narrowing carries.
    asOf: done ? pages?.[0]?.as_of : threads.data?.as_of,
    marks,
    ready: !reads || shownOutcome?.ready === true,
    refused: reads && shownOutcome?.refused === true,
    rows: listed,
    nextCursor:
      done && read === shownOutcome?.rows && !more.isFetching
        ? behind === "answers"
          ? `answers:${answerPages?.at(-1)?.offset ?? 0}`
          : (pages?.at(-1)?.next_cursor ?? undefined)
        : undefined,
    prefetchMore:
      done && behind !== undefined
        ? () => void readInBackground(client, () => more.fetchNextPage({ cancelRefetch: false }))
        : undefined,
    showMore:
      done && behind !== undefined
        ? () =>
            void nextPageRead.retry<unknown>(moreKey, () => {
              // Join a live next-page fetch, but replace a whole-query refresh that would
              // answer no next page. Read the live metadata because near-end paging may
              // have started since this render.
              const forward =
                client.getQueryCache().get(hashKey(moreKey))?.state.fetchMeta?.fetchMore
                  ?.direction === "forward";
              return more.fetchNextPage({ cancelRefetch: !forward });
            })
        : undefined,
    showingMore: done && nextPageRead.retrying(moreKey, more.isFetchingNextPage),
  };
}
