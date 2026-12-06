import { type FetchStatus, useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { type RefObject, useMemo, useRef } from "react";

import { dismissedThreadsQuery, inboxThreadsQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { useIsHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

/** The Inbox read's answer where it holds no thread, which the route sends as `rows: null`: one
 *  array, so the motion hold is handed the same one on every render. */
const NO_THREADS: readonly MyReplyRow[] = [];

/** The thread side of the Inbox: the rows it lists, the mark a write over that list carries, and
 *  the page behind **Show more** where the list is paged. */
export interface InboxThreadRows {
  /** The read mark of the list read these rows came from, which **Mark all read** and a
   *  **Select all** dismiss both carry. */
  readonly asOf: string | undefined;
  /** Whether `rows` are the answer of the read they come from: false while that read is out, was
   *  refused with no answer before it, or is not asked (until the sign-in read says the reader is
   *  a person), so nothing counted over them stands for a list not read yet. A count over them is
   *  drawn only once that read has answered. In the Dismissed view the read is the pages read so
   *  far, which are the rows the list holds and a filter narrows: it has answered once its first
   *  page is in, and a count counts those pages while **Show more** has more to read. A list
   *  narrowed to asks lists no thread whatever the read says, so its none is the answer. */
  readonly answered: boolean;
  /** Whether the list draws every thread row it will draw from this read: the read of the list
   *  showing has settled with an error, or with rows the pointer hold has handed on (`rows`), or
   *  this list reads none - asks only, or a principal that is no person. A read that lands while
   *  a pointer travels over the list is not drawn until the pointer settles, and until then the
   *  list holds none of its rows. */
  readonly ready: boolean;
  /** Whether the read of the list showing - the Inbox read, or the Dismissed view's paged read -
   *  stands refused: the newest of its fetches to settle failed after its retries, so the list
   *  cannot say which of the reader's threads it holds, and `rows` are what an earlier read
   *  answered (in the Dismissed view, the pages before a refused **Show more**), or none. A write
   *  by hand into the read's answer - a dismiss or **Mark all read**, either one's rollback, a
   *  post's correction - changes no fetch's outcome and leaves the refusal standing, and so does
   *  each fetch that starts after it, until one answers. False where this list reads none: asks
   *  only, or a principal that is no person. */
  readonly refused: boolean;
  readonly rows: readonly InboxListRow[];
  /** Reads the next page of the Dismissed view, or undefined where there is none to read: the
   *  Inbox's own list is unpaged, and the last dismissed page names no next cursor. */
  readonly showMore: (() => void) | undefined;
  /** Whether the page **Show more** asks for is already on its way. */
  readonly showingMore: boolean;
}

/**
 * Whether `read` stands refused, from how its fetches ended, which a write by hand into its
 * answer does not change. Such a write (`setQueryData`: a dismiss, Mark all read, either one's
 * rollback, a post's correction) marks the query a success and empties its error, but leaves its
 * `failureReason`, the error the newest fetch to settle ended in, as it was. A fetch that answers
 * empties it, one refused after its retries sets it, and one given up puts back the state from
 * before it.
 *
 * While a fetch is out, `failureReason` is that fetch's own: TanStack empties it as the fetch
 * starts and sets it at each try that fails before a retry. So the outcome seen while the read was
 * last idle stands until the fetch settles. It is written in render: one state writes one outcome,
 * so a render React repeats or throws away writes nothing another would not. Each read keeps its
 * own, and an observer of a read that is not asked still sees its state, so a write by hand into
 * the read of the view that is not showing leaves its refusal standing for the reader's way back.
 *
 * Where no idle state of the read was seen - the list mounted with a fetch of it out - the
 * query's own state says it: a fetched read that holds an error, or holds no data, which only a
 * refusal leaves. TanStack keeps the `error` status of a query that holds an answer while its next
 * fetch is out, and puts one that holds none back to `pending` (`fetchState`).
 */
function useStandingRefusal(read: {
  readonly data: unknown;
  readonly failureReason: unknown;
  readonly fetchStatus: FetchStatus;
  readonly isError: boolean;
  readonly isFetched: boolean;
}): boolean {
  const settled = useRef<boolean | undefined>(undefined);
  if (read.fetchStatus === "idle") settled.current = read.failureReason !== null;
  return settled.current ?? (read.isFetched && (read.isError || read.data === undefined));
}

/**
 * The reader's own threads as Inbox rows: the unpaged read of their Inbox, the paged read of what
 * they have dismissed out of it, and the pointer hold over whichever is showing.
 *
 * A thread stays in the Inbox, read or not, until it is dismissed, so the Inbox read answers for
 * every row the list draws and reading one takes nothing away. The Dismissed read answers newest
 * dismissal first, `INBOX_DISMISSED_PAGE` rows at a time, and **Show more** follows its cursor.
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
  // The reader's own threads, in one unpaged read. The route needs the `person` scope, which a
  // signed-in browser holds, so the list only asks once the sign-in read says the principal is a
  // user; neither read is made for the view that is not showing.
  const human = useIsHuman();
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: human && !asksOnly && show === "inbox",
  });
  const dismissed = useInfiniteQuery({
    ...dismissedThreadsQuery(),
    enabled: human && !asksOnly && show === "dismissed",
  });
  const threadsRefused = useStandingRefusal(threads);
  const dismissedRefused = useStandingRefusal(dismissed);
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
  // A refetch can land while a pointer travels between rows; adopt it once that pointer settles.
  const adopted = useMotionHold(read, listRef);
  const listed = asksOnly ? [] : (adopted ?? []);
  const reads = human && !asksOnly;
  const shownRead = show === "dismissed" ? dismissed : threads;
  const refused = reads && (show === "dismissed" ? dismissedRefused : threadsRefused);
  return {
    answered: asksOnly || adopted !== undefined,
    // The mark of the read these rows came from: the Dismissed view's is its first page's, the
    // one snapshot its cursor walks on from.
    asOf: show === "dismissed" ? pages?.[0]?.as_of : threads.data?.as_of,
    // A settled read whose rows the hold still keeps back is not ready: the hold's first value
    // is the `undefined` from before the read landed. A read that answered no rows at all (`rows:
    // null`) has nothing to keep back.
    ready:
      !reads ||
      (shownRead.isFetched && (shownRead.isError || read === undefined || adopted !== undefined)),
    refused,
    rows: listed.map((thread): InboxListRow => ({ kind: "thread", thread })),
    showMore:
      show === "dismissed" && dismissed.hasNextPage
        ? () => void dismissed.fetchNextPage()
        : undefined,
    showingMore: dismissed.isFetchingNextPage,
  };
}
