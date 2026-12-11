import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryState,
  useInfiniteQuery,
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

import { dismissedThreadsQuery, inboxThreadsQuery, whoAmIQuery } from "../../api/queries";
import { readInBackground } from "../../api/read-purpose";
import { useReadRetries } from "../../api/read-retry";
import type { MyReplyRow } from "../../api/types";
import { isHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

/** The Inbox read's answer where it holds no thread, which the route sends as `rows: null`: one
 *  array, so the motion hold is handed the same one on every render. */
const NO_THREADS: readonly MyReplyRow[] = [];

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
  /** The next Dismissed cursor, exposed to automatic paging once its rows are in the list. */
  readonly nextCursor: string | undefined;
  /** Automatically prefetches the next Dismissed page as a background read. */
  readonly prefetchMore: (() => void) | undefined;
  /** Reads the next Dismissed page for a person's press, promoting and joining a next-page read
   *  already out rather than cancelling it. Undefined where there is no next page. */
  readonly showMore: (() => void) | undefined;
  /** Whether a person waits on the next page, not an automatic prefetch waiting for admission. */
  readonly showingMore: boolean;
}

/** A completed read's rows and metadata, adopted together so neither a first refusal nor its
 *  replacement can change the list before its rows are drawn. Undefined rows are still unknown,
 *  not an answer of no threads. */
interface ThreadOutcome {
  readonly rows: readonly MyReplyRow[] | undefined;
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
 * The reader's own threads as Inbox rows: the unpaged read of their Inbox, the paged read of what
 * they have dismissed out of it, and the pointer hold over whichever is showing.
 *
 * A thread stays in the Inbox, read or not, until it is dismissed explicitly or by an own
 * answer, review or decline of its ask. Reading a thread, or replying in it, takes nothing away.
 * The Dismissed read answers newest dismissal first, `INBOX_DISMISSED_PAGE` rows at a time.
 * Scrolling near the end or pressing **Show more** follows its cursor.
 */
export function useInboxThreadRows({
  asksOnly,
  listRef,
  show,
}: {
  /** Whether this list is narrowed to asks (an agent filter, or `?section=needs-you`), which
   *  lists no thread row at all. */
  asksOnly: boolean;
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
  const dismissedRead = dismissedThreadsQuery();
  const dismissed = useInfiniteQuery({
    ...dismissedRead,
    enabled: human && !asksOnly && show === "dismissed",
  });
  const pages = dismissed.data?.pages;
  // One array per set of pages, and the same array until they change: the motion hold adopts what
  // it is given by identity (`motion-hold.ts`), so a fresh `flatMap` on every render would have it
  // adopt - and so re-render - for ever. The Inbox read above hands over its own `rows`, which the
  // query cache keeps for it. Either is undefined only while it has no answer.
  const paged = useMemo(() => pages?.flatMap((page) => page.rows ?? []), [pages]);
  const read =
    show === "dismissed"
      ? paged
      : threads.data === undefined
        ? undefined
        : (threads.data.rows ?? NO_THREADS);
  const adoptedRows = useMotionHold(read, listRef);
  const reads = human && !asksOnly;
  const shownRead = show === "dismissed" ? dismissed : threads;
  const readRefused = reads && (show === "dismissed" ? dismissedRefused : threadsRefused);
  const fetched = shownRead.isFetched;
  const outcome = useMemo<ThreadOutcome | undefined>(
    () =>
      read === undefined && !fetched && !readRefused
        ? undefined
        : { rows: read, ready: fetched, refused: readRefused },
    [read, fetched, readRefused]
  );
  // The row hold stays armed for first rows even after a refusal. Metadata must not overtake
  // those rows: offer only the last drawn outcome until the row hold has adopted them.
  const committedOutcome = useRef<ThreadOutcome | undefined>(undefined);
  const shownOutcome = useMotionHold(
    read !== adoptedRows ? committedOutcome.current : outcome,
    listRef
  );
  useLayoutEffect(() => {
    committedOutcome.current = shownOutcome;
  }, [shownOutcome]);
  const listed = asksOnly ? NO_THREADS : (shownOutcome?.rows ?? NO_THREADS);
  return {
    adopting: read !== adoptedRows || outcome !== shownOutcome,
    answered: asksOnly || (principal !== undefined && !human) || shownOutcome?.rows !== undefined,
    // The mark of the read these rows came from: the Dismissed view's is its first page's, the
    // one snapshot its cursor walks on from.
    asOf: show === "dismissed" ? pages?.[0]?.as_of : threads.data?.as_of,
    ready: !reads || shownOutcome?.ready === true,
    refused: reads && shownOutcome?.refused === true,
    rows: listed.map((thread): InboxListRow => ({ kind: "thread", thread })),
    nextCursor:
      show === "dismissed" && read === shownOutcome?.rows && !dismissed.isFetching
        ? (pages?.at(-1)?.next_cursor ?? undefined)
        : undefined,
    prefetchMore:
      show === "dismissed" && dismissed.hasNextPage
        ? () =>
            void readInBackground(client, () => dismissed.fetchNextPage({ cancelRefetch: false }))
        : undefined,
    showMore:
      show === "dismissed" && dismissed.hasNextPage
        ? () =>
            void nextPageRead.retry(dismissedRead.queryKey, () => {
              // Read the live fetch, not the render's snapshot: near-end paging may have started
              // since that render. Joining a whole-list refetch would read no next page.
              const forward =
                client.getQueryCache().get(DISMISSED_HASH)?.state.fetchMeta?.fetchMore
                  ?.direction === "forward";
              return dismissed.fetchNextPage({ cancelRefetch: !forward });
            })
        : undefined,
    showingMore: nextPageRead.retrying(dismissedRead.queryKey, dismissed.isFetchingNextPage),
  };
}
