import {
  hashKey,
  type InfiniteData,
  type QueryKey,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type RefObject, useLayoutEffect, useMemo, useRef } from "react";

import { approvalDocumentReadKeys } from "../../api/other-reads";
import {
  hasAnswer,
  type PageRead,
  useLastError,
  usePageRead,
  usePageReads,
  useRefusedReads,
} from "../../api/page-error";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAgreementsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { watchListItemRecovery } from "../../api/query-client";
import type { MyAgreementRow, MyAnswerRow, MyReplyRow } from "../../api/types";
import { type ButtonRead, nextPageRead } from "../../components/read-button";
import { isHuman } from "../../hooks/useIsHuman";
import { readRefusedItem } from "../refs/refused-item-read";
import { type InboxShow, nodeRouteFromHref } from "../refs/routes";
import { referenceReadKeys } from "../refs/target-id";
import { doneRows } from "./done";
import { type InboxListRow, inboxRowReadKeys, type RefusedReads } from "./list-row";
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
    readonly data: { readonly rows?: readonly MyAgreementRow[] | null } | undefined;
    readonly error: Error | null;
    readonly fetchStatus: ButtonRead["fetchStatus"];
    readonly refetch: PageRead["refetch"];
  }[]
) {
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
  return { byEvent, known, reads: results };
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
  readonly refusedReads: RefusedReads;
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

type ReplyPage = { readonly rows?: readonly MyReplyRow[] | null };
type AnswerPage = { readonly rows?: readonly MyAnswerRow[] | null };

function* threadReadKeys(data: ReplyPage | InfiniteData<ReplyPage>): Iterable<QueryKey> {
  for (const page of "pages" in data ? data.pages : [data]) {
    for (const thread of page.rows ?? []) {
      yield* inboxRowReadKeys({ kind: "thread", thread });
      for (const document of thread.approval_documents ?? []) {
        if (document.address !== undefined) yield* approvalDocumentReadKeys(document);
      }
    }
  }
}

function* answerReadKeys(data: InfiniteData<AnswerPage>): Iterable<QueryKey> {
  for (const page of data.pages) {
    for (const row of page.rows ?? []) {
      yield ["ask", row.ask_id];
      yield* referenceReadKeys(nodeRouteFromHref(row.ref));
      if (row.question_document != null) yield ["artifact", row.question_document];
      for (const document of row.approval_documents ?? []) {
        if (document.address !== undefined) yield* approvalDocumentReadKeys(document);
      }
    }
  }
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
  const refused = useRefusedReads();
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: human && !asksOnly && show === "inbox",
  });
  const threadsRead = usePageRead(inboxThreadsQuery().queryKey, threads);
  const done = show === "done";
  const client = useQueryClient();
  useLayoutEffect(() => {
    if (!human || asksOnly || (!done && show !== "inbox")) return;
    const threadList = done ? dismissedThreadsQuery() : inboxThreadsQuery();
    const read = (key: QueryKey) => readRefusedItem(client, key);
    const stopThreads = watchListItemRecovery(
      client,
      hashKey(threadList.queryKey),
      threadReadKeys,
      read
    );
    if (!done) return stopThreads;
    const stopAnswers = watchListItemRecovery(
      client,
      hashKey(myAnswersQuery().queryKey),
      answerReadKeys,
      read
    );
    return () => {
      stopThreads();
      stopAnswers();
    };
  }, [asksOnly, client, done, human, show]);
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
  const marksRefused = markReads.some((read) => read.kind === "refused");
  const marks: DoneMarks = {
    byEvent: marksRefused
      ? marksByAnswer(marked.reads.filter((_, index) => markReads[index]?.kind !== "refused"))
          .byEvent
      : marked.byEvent,
    error: marksError instanceof Error ? marksError : undefined,
    known: marked.known && !marksRefused,
  };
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
    if (row.kind === "ask") return refused(inboxRowReadKeys(row)) ? undefined : row;
    if (row.kind === "thread") {
      const source = row.thread.dismissed_at === undefined ? threadsRead : dismissedRead;
      return source.kind === "refused" || refused(inboxRowReadKeys(row)) ? undefined : row;
    }
    const thread =
      row.answered.thread === undefined
        ? undefined
        : readableRow({ kind: "thread", thread: row.answered.thread });
    if (answersRead.kind === "refused" || refused(inboxRowReadKeys(row))) return thread;
    if (thread !== undefined || row.answered.thread === undefined) return row;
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
    refusedReads: refused,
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
