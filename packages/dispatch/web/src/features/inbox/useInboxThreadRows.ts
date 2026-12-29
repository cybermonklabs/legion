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
  type PageRead,
  readFailed,
  usePageRead,
  usePageReads,
} from "../../api/page-error";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAgreementsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { MyAgreementRow, MyReplyRow } from "../../api/types";
import { type ButtonRead, nextPageRead } from "../../components/read-button";
import { isHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import { doneRows } from "./done";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

const NO_THREADS: readonly MyReplyRow[] = [];
const NO_ROWS: readonly InboxListRow[] = [];

export interface DoneMarks {
  readonly byEvent: ReadonlyMap<number, MyAgreementRow>;
  readonly error: Error | undefined;
  readonly known: boolean;
}

const NO_MARKS = { byEvent: new Map<number, MyAgreementRow>(), known: true, reads: [] };

function marksByAnswer(
  results: readonly {
    readonly data?: { readonly rows?: readonly MyAgreementRow[] | null };
    readonly error: Error | null;
    readonly fetchStatus: ButtonRead["fetchStatus"];
    readonly refetch: PageRead["refetch"];
  }[]
): Omit<DoneMarks, "error"> & { readonly reads: Parameters<typeof usePageReads>[1] } {
  if (results.length === 0) return NO_MARKS;
  const byEvent = new Map<number, MyAgreementRow>();
  let known = true;
  for (const result of results) {
    for (const mark of result.data?.rows ?? []) {
      if (mark.through_token === undefined) byEvent.set(mark.answer_event_id, mark);
    }
    if (result.data === undefined && (result.error !== null || result.fetchStatus !== "idle")) {
      known = false;
    }
  }
  return {
    byEvent,
    known,
    reads: results.map(({ data, error, fetchStatus, refetch }) => ({
      data,
      error,
      fetchStatus,
      refetch,
    })),
  };
}

export interface ReadRetry {
  readonly onRetry: () => void;
  readonly reads: readonly ButtonRead[];
}

/** What is known of the rows a list was built from: three facts, each its own, since more than
 *  one can hold at once - a read that failed beside another still out. A list that names the
 *  rows it has (the Filter panel's Project list) and a line that says nothing matches both
 *  follow it. `failed` is what the reads say now: a refusal is not held back for the pointer,
 *  since it is about the rows already drawn as much as the ones that did not land. `more` and
 *  `reading` are of the rows as drawn, which the pointer's hold keeps. */
export interface RowsRead {
  /** A read that lists these rows failed, so a row, and a value of it, may be missing. */
  readonly failed: boolean;
  /** Another page of these rows is still to read: Done's **Show more**. */
  readonly more: boolean;
  /** A read that lists these rows has yet to answer. */
  readonly reading: boolean;
}

export interface InboxThreadRows {
  readonly adopting: boolean;
  readonly asOf: string | undefined;
  readonly answered: boolean;
  readonly ready: boolean;
  readonly refused: boolean;
  readonly rows: readonly InboxListRow[];
  readonly rowsRead: RowsRead;
  readonly nextCursor: string | undefined;
  readonly showMore: { readonly read: ButtonRead; readonly start: () => void } | undefined;
  readonly answersError: Error | undefined;
  readonly answersRetry: ReadRetry;
  readonly dismissedError: Error | undefined;
  readonly dismissedRetry: ReadRetry;
  readonly marks: DoneMarks;
  readonly marksRetry: ReadRetry;
}

interface ThreadOutcome {
  readonly more: boolean;
  readonly rows: readonly InboxListRow[] | undefined;
  readonly ready: boolean;
  readonly refused: boolean;
}

const THREADS_HASH = hashKey(inboxThreadsQuery().queryKey);
const DISMISSED_HASH = hashKey(dismissedThreadsQuery().queryKey);
const THREAD_READS: readonly string[] = [THREADS_HASH, DISMISSED_HASH];

interface ThreadRefusals {
  readonly listeners: Set<() => void>;
  readonly refused: WeakSet<Query>;
}

const threadRefusals = new WeakMap<QueryClient, ThreadRefusals>();

function holdsRefusal({ data, dataUpdateCount, errorUpdateCount, status }: QueryState): boolean {
  return errorUpdateCount + dataUpdateCount > 0 && (status === "error" || data === undefined);
}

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

export function useInboxThreadRows({
  asksOnly,
  keptAt,
  listRef,
  show,
}: {
  asksOnly: boolean;
  keptAt: ReadonlyMap<string, string>;
  listRef: RefObject<HTMLElement | null>;
  show: InboxShow;
}): InboxThreadRows {
  const threadsRefused = useFetchRefusal(THREADS_HASH);
  const dismissedRefused = useFetchRefusal(DISMISSED_HASH);
  const principal = useQuery(whoAmIQuery()).data;
  const human = isHuman(principal);
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: human && !asksOnly && show === "inbox",
  });
  const done = show === "done";
  const dismissed = useInfiniteQuery({
    ...dismissedThreadsQuery(),
    enabled: human && !asksOnly && done,
  });
  const answers = useInfiniteQuery({ ...myAnswersQuery(), enabled: human && !asksOnly && done });
  const answersRead = usePageRead(myAnswersQuery().queryKey, answers);
  const dismissedRead = usePageRead(dismissedThreadsQuery().queryKey, dismissed);
  const answersFailed = readFailed(answers);
  const dismissedFailed = readFailed(dismissed);
  const pages = dismissed.data?.pages;
  const answerPages = answers.data?.pages;
  const markQueries = (done ? (answerPages ?? []) : []).map((page) => {
    const askIds = [...new Set((page.rows ?? []).map((row) => row.ask_id))].sort();
    return { ...myAgreementsQuery(askIds), enabled: human && askIds.length > 0 };
  });
  const marked = useQueries({ combine: marksByAnswer, queries: markQueries });
  const markReads = usePageReads(
    markQueries.map(({ queryKey }) => queryKey),
    marked.reads
  );
  const failedMarks = markReads.filter((read) => read.error != null);
  const marksError = failedMarks.find((read) => read.error instanceof Error)?.error;
  const marks = useMemo<DoneMarks>(
    () => ({
      byEvent: marked.byEvent,
      error: marksError instanceof Error ? marksError : undefined,
      known: marked.known,
    }),
    [marked.byEvent, marked.known, marksError]
  );
  const marksRetry: ReadRetry = {
    onRetry: () => {
      for (const read of failedMarks) void read.refetch();
    },
    reads: failedMarks,
  };
  const paged = useMemo(() => pages?.flatMap((page) => page.rows ?? []), [pages]);
  const answered = useMemo(() => answerPages?.flatMap((page) => page.rows ?? []), [answerPages]);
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
  const adoptedRows = useMotionHold(read, listRef, { of: show });
  const reads = human && !asksOnly;
  const readRefused = reads && (done ? dismissedRefused : threadsRefused);
  const fetched = done
    ? (dismissed.isFetched || dismissedFailed) && (answers.isFetched || answersFailed)
    : threads.isFetched;
  const unread = done && doneRead?.behind !== undefined;
  const outcome = useMemo<ThreadOutcome | undefined>(
    () =>
      read === undefined && !fetched && !readRefused
        ? undefined
        : { more: unread, ready: fetched, refused: readRefused, rows: read },
    [read, fetched, readRefused, unread]
  );
  const committedOutcome = useRef<ThreadOutcome | undefined>(undefined);
  const shownOutcome = useMotionHold(
    read !== adoptedRows ? committedOutcome.current : outcome,
    listRef,
    { of: show }
  );
  useLayoutEffect(() => {
    committedOutcome.current = shownOutcome;
  }, [shownOutcome]);
  const listed = asksOnly ? NO_ROWS : (shownOutcome?.rows ?? NO_ROWS);
  const behind = doneRead?.behind;
  const more = behind === "answers" ? answers : dismissed;
  const ready = !reads || shownOutcome?.ready === true;
  const rowsRead: RowsRead = {
    failed: readRefused || (reads && done && (answersFailed || dismissedFailed)),
    more: reads && shownOutcome?.more === true,
    reading: !ready,
  };
  return {
    adopting: read !== adoptedRows || outcome !== shownOutcome,
    answered: asksOnly || (principal !== undefined && !human) || shownOutcome?.rows !== undefined,
    answersError: done && answersRead.error instanceof Error ? answersRead.error : undefined,
    answersRetry: { onRetry: () => void answers.refetch(), reads: [answersRead] },
    dismissedError:
      done && dismissedRead.error instanceof Error ? dismissedRead.error : undefined,
    dismissedRetry: { onRetry: () => void dismissed.refetch(), reads: [dismissedRead] },
    asOf: done ? pages?.[0]?.as_of : threads.data?.as_of,
    marks,
    marksRetry,
    ready,
    refused: reads && shownOutcome?.refused === true,
    rows: listed,
    rowsRead,
    nextCursor:
      done && read === shownOutcome?.rows && !more.isFetching
        ? behind === "answers"
          ? `answers:${answerPages?.at(-1)?.offset ?? 0}`
          : (pages?.at(-1)?.next_cursor ?? undefined)
        : undefined,
    showMore:
      done && behind !== undefined
        ? { read: nextPageRead(more), start: () => void more.fetchNextPage() }
        : undefined,
  };
}
