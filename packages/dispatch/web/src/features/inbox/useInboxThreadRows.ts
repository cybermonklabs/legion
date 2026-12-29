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
import type { MyAgreementRow, MyReplyRow } from "../../api/types";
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

const NO_MARKS: DoneMarks = { byEvent: new Map(), error: undefined, known: true };

const NO_RETRY: ReadRetry = { onRetry: () => {}, retrying: false };

function marksByAnswer(
  results: readonly {
    readonly data?: { readonly rows?: readonly MyAgreementRow[] | null };
    readonly error: Error | null;
    readonly fetchStatus: string;
    readonly refetch: () => Promise<unknown>;
  }[]
): { readonly marks: DoneMarks; readonly marksRetry: ReadRetry } {
  if (results.length === 0) return { marks: NO_MARKS, marksRetry: NO_RETRY };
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
  const failed = results.filter((result) => result.error !== null);
  return {
    marks: { byEvent, error, known },
    marksRetry: {
      onRetry: () => {
        for (const result of failed) void result.refetch();
      },
      retrying: failed.some((result) => result.fetchStatus === "fetching"),
    },
  };
}

export interface ReadRetry {
  readonly onRetry: () => void;
  readonly retrying: boolean;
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
  readonly showMore: (() => void) | undefined;
  readonly showingMore: boolean;
  readonly answersError: Error | undefined;
  readonly answersRetry: ReadRetry;
  readonly dismissedError: Error | undefined;
  readonly dismissedRetry: ReadRetry;
  readonly marks: DoneMarks;
  readonly muteHeld: boolean | undefined;
  readonly muteStatusUnavailable: boolean;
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
  const pages = dismissed.data?.pages;
  const answerPages = answers.data?.pages;
  const { marks, marksRetry } = useQueries({
    combine: marksByAnswer,
    queries: (done ? (answerPages ?? []) : []).map((page) => {
      const askIds = [...new Set((page.rows ?? []).map((row) => row.ask_id))].sort();
      return { ...myAgreementsQuery(askIds), enabled: human && askIds.length > 0 };
    }),
  });
  const paged = useMemo(() => pages?.flatMap((page) => page.rows ?? []), [pages]);
  const answered = useMemo(() => answerPages?.flatMap((page) => page.rows ?? []), [answerPages]);
  const doneRead = useMemo(() => {
    if (!done) return undefined;
    if (paged === undefined && !dismissed.isError) return undefined;
    if (answered === undefined && !answers.isError) return undefined;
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
    answers.isError,
    dismissed.hasNextPage,
    dismissed.isError,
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
    ? (dismissed.isFetched || dismissed.isError) && (answers.isFetched || answers.isError)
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
  const muteHeld = done
    ? pages !== undefined && pages.every((page) => typeof page.mute_held === "boolean")
      ? pages.some((page) => page.mute_held === true)
      : undefined
    : threads.data?.mute_held;
  const ready = !reads || shownOutcome?.ready === true;
  const rowsRead: RowsRead = {
    failed: readRefused || (reads && done && (answers.isError || dismissed.isError)),
    more: reads && shownOutcome?.more === true,
    reading: !ready,
  };
  return {
    adopting: read !== adoptedRows || outcome !== shownOutcome,
    answered: asksOnly || (principal !== undefined && !human) || shownOutcome?.rows !== undefined,
    answersError: done && answers.isError ? answers.error : undefined,
    answersRetry: { onRetry: () => void answers.refetch(), retrying: answers.isFetching },
    dismissedError: done && dismissed.isError ? dismissed.error : undefined,
    dismissedRetry: { onRetry: () => void dismissed.refetch(), retrying: dismissed.isFetching },
    asOf: done ? pages?.[0]?.as_of : threads.data?.as_of,
    marks,
    marksRetry,
    muteHeld,
    muteStatusUnavailable: done && pages !== undefined && muteHeld === undefined,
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
    showMore: done && behind !== undefined ? () => void more.fetchNextPage() : undefined,
    showingMore: done && more.isFetchingNextPage,
  };
}
