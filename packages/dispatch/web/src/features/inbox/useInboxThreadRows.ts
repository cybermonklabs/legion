import { useInfiniteQuery, useQueries, useQuery } from "@tanstack/react-query";
import { type RefObject, useLayoutEffect, useMemo, useRef } from "react";

import {
  hasAnswer,
  type PageRead,
  useLastError,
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

export interface RowsRead {
  readonly failed: boolean;
  readonly more: boolean;
  readonly reading: boolean;
}

export interface InboxThreadRows {
  readonly adopting: boolean;
  readonly anyAnswered: boolean;
  readonly asOf: string | undefined;
  readonly answered: boolean;
  readonly ready: boolean;
  readonly refused: boolean;
  readonly reads: readonly PageRead[];
  readonly readableRow: (row: InboxListRow) => InboxListRow | undefined;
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
  const principal = useQuery(whoAmIQuery()).data;
  const human = isHuman(principal);
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: human && !asksOnly && show === "inbox",
  });
  const threadsRead = usePageRead(inboxThreadsQuery().queryKey, threads);
  const done = show === "done";
  const dismissed = useInfiniteQuery({
    ...dismissedThreadsQuery(),
    enabled: human && !asksOnly && done,
  });
  const answers = useInfiniteQuery({ ...myAnswersQuery(), enabled: human && !asksOnly && done });
  const answersRead = usePageRead(myAnswersQuery().queryKey, answers);
  const dismissedRead = usePageRead(dismissedThreadsQuery().queryKey, dismissed);
  const answersFailed = answersRead.kind !== "loading" && answersRead.kind !== "current";
  const dismissedFailed = dismissedRead.kind !== "loading" && dismissedRead.kind !== "current";
  const threadsRefusal = useLastError(
    threadsRead.kind === "refused" && threads.data !== undefined ? threadsRead.error : undefined
  );
  const answersRefusal = useLastError(
    answersRead.kind === "refused" && answers.data !== undefined ? answersRead.error : undefined
  );
  const dismissedRefusal = useLastError(
    dismissedRead.kind === "refused" && dismissed.data !== undefined
      ? dismissedRead.error
      : undefined
  );
  const motionScope = useMemo(
    () => ({ answersRefusal, dismissedRefusal, show, threadsRefusal }),
    [answersRefusal, dismissedRefusal, show, threadsRefusal]
  );
  const pages = dismissedRead.replaced ? undefined : dismissed.data?.pages;
  const answerPages = answersRead.replaced ? undefined : answers.data?.pages;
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
      more: {
        answers: !answersRead.replaced && answers.hasNextPage,
        dismissed: !dismissedRead.replaced && dismissed.hasNextPage,
      },
    });
  }, [
    answered,
    answers.hasNextPage,
    answersRead.replaced,
    answersFailed,
    dismissed.hasNextPage,
    dismissedRead.replaced,
    dismissedFailed,
    done,
    keptAt,
    paged,
  ]);
  const inboxRows = useMemo(
    () =>
      threadsRead.replaced || threads.data === undefined
        ? undefined
        : (threads.data.rows ?? NO_THREADS).map(
            (thread): InboxListRow => ({ kind: "thread", thread })
          ),
    [threads.data, threadsRead.replaced]
  );
  const read = done ? doneRead?.rows : inboxRows;
  const adoptedRows = useMotionHold(read, listRef, { of: motionScope });
  const reads = human && !asksOnly;
  const readRefused = reads && (done ? dismissedRead.replaced : threadsRead.replaced);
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
    { of: motionScope }
  );
  useLayoutEffect(() => {
    committedOutcome.current = shownOutcome;
  }, [shownOutcome]);
  const readableRow = (row: InboxListRow): InboxListRow | undefined => {
    if (row.kind === "ask") return row;
    if (row.kind === "thread") {
      const source = row.thread.dismissed_at === undefined ? threadsRead : dismissedRead;
      return source.kind === "refused" ? undefined : row;
    }
    if (answersRead.kind === "refused") {
      return dismissedRead.kind === "refused" || row.answered.thread === undefined
        ? undefined
        : { kind: "thread", thread: row.answered.thread };
    }
    if (dismissedRead.kind !== "refused" || row.answered.thread === undefined) return row;
    return {
      answered: {
        ...row.answered,
        handledAt: row.answered.entries[0].at,
        thread: undefined,
      },
      kind: "answered",
    };
  };
  const listed = asksOnly
    ? NO_ROWS
    : (shownOutcome?.rows ?? NO_ROWS).flatMap((row) => readableRow(row) ?? []);
  const behind = doneRead?.behind;
  const more = behind === "answers" ? answers : dismissed;
  const ready = !reads || shownOutcome?.ready === true;
  const rowsRead: RowsRead = {
    failed: reads && (done ? answersFailed || dismissedFailed : threadsRead.error != null),
    more: reads && shownOutcome?.more === true,
    reading: !ready,
  };
  return {
    adopting: read !== adoptedRows || outcome !== shownOutcome,
    anyAnswered: [threadsRead, answersRead, dismissedRead].some(hasAnswer),
    answered: asksOnly || (principal !== undefined && !human) || shownOutcome?.rows !== undefined,
    answersError:
      done && answersRead.replaced && answersRead.error instanceof Error
        ? answersRead.error
        : undefined,
    answersRetry: { onRetry: () => void answers.refetch(), reads: [answersRead] },
    dismissedError:
      done && dismissedRead.replaced && dismissedRead.error instanceof Error
        ? dismissedRead.error
        : undefined,
    dismissedRetry: { onRetry: () => void dismissed.refetch(), reads: [dismissedRead] },
    asOf: done ? pages?.[0]?.as_of : threadsRead.replaced ? undefined : threads.data?.as_of,
    marks,
    marksRetry,
    ready,
    reads: reads ? (done ? [answersRead, dismissedRead] : [threadsRead]) : [],
    readableRow,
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
