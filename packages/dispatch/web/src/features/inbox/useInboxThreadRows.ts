import type { MyAgreementRow, MyRepliesResponse, MyReplyRow } from "@legion/contracts";
import { MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";
import { useInfiniteQuery, useQueries, useQuery } from "@tanstack/react-query";
import { type RefObject, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { errorWorthRetry } from "../../api/client";
import { rowLabelsOf } from "../../api/inbox-one-read";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAgreementsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import { isHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import { checkInThreadsQuery } from "./check-ins/queries";
import { doneRows } from "./done";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

const NO_THREADS: readonly MyReplyRow[] = [];
const NO_ROWS: readonly InboxListRow[] = [];
const NO_LABELS: readonly string[] = [];

function useSameLabels(labels: readonly string[]): readonly string[] {
  const held = useRef(labels);
  if (
    held.current !== labels &&
    (held.current.length !== labels.length ||
      held.current.some((label, at) => labels[at] !== label))
  ) {
    held.current = labels;
  }
  return held.current;
}

export function withCheckInRows(
  rows: readonly MyReplyRow[],
  checkIns: MyRepliesResponse | undefined
): readonly MyReplyRow[] {
  if (checkIns === undefined) return rows;
  const listed = new Set(rows.map((row) => row.thread_id));
  const added = (checkIns.rows ?? NO_THREADS).filter((row) => !listed.has(row.thread_id));
  return added.length === 0 ? rows : [...rows, ...added];
}

export interface DoneMarks {
  readonly byEvent: ReadonlyMap<number, MyAgreementRow>;
  readonly error: Error | undefined;
  readonly known: boolean;
}

const NO_MARKS: DoneMarks = { byEvent: new Map(), error: undefined, known: true };

interface RetriedRead {
  readonly fetchStatus: string;
  readonly refetch: () => Promise<unknown>;
}

function retryOf(reads: readonly RetriedRead[], error: unknown): ReadRetry {
  return {
    error,
    onRetry: () => Promise.all(reads.map((read) => read.refetch())),
    retrying: reads.some((read) => read.fetchStatus !== "idle"),
  };
}

const NO_RETRY = retryOf([], undefined);

function marksByAnswer(
  results: readonly (RetriedRead & {
    readonly data?: { readonly rows?: readonly MyAgreementRow[] | null };
    readonly error: Error | null;
  })[]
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
    marksRetry: retryOf(failed, errorWorthRetry(failed.map((result) => result.error))),
  };
}

export interface ReadRetry {
  readonly error: unknown;
  readonly onRetry: () => Promise<unknown>;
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
  readonly showMore: (() => Promise<unknown>) | undefined;
  readonly showingMore: boolean;
  readonly answersError: Error | undefined;
  readonly answersRetry: ReadRetry;
  readonly dismissedError: Error | undefined;
  readonly dismissedRetry: ReadRetry;
  readonly marks: DoneMarks;
  readonly marksRetry: ReadRetry;
  readonly labelsSent: readonly string[];
}

interface ThreadOutcome {
  readonly labels: readonly string[];
  readonly more: boolean;
  readonly rows: readonly InboxListRow[] | undefined;
  readonly ready: boolean;
  readonly refused: boolean;
}

export function useInboxThreadRows({
  asksOnly,
  checkIns = false,
  keptAt,
  labels = NO_LABELS,
  listRef,
  show,
}: {
  asksOnly: boolean;
  checkIns?: boolean;
  keptAt: ReadonlyMap<string, string>;
  labels?: readonly string[];
  listRef: RefObject<HTMLElement | null>;
  show: InboxShow;
}): InboxThreadRows {
  const [labelsServed, setLabelsServed] = useState(false);
  const doneLabels = useSameLabels(
    labelsServed ? (labels ?? NO_LABELS).slice(0, MAX_ISSUE_LABELS) : NO_LABELS
  );
  const threadsError = useFailedRead(inboxThreadsQuery().queryKey)?.error;
  const dismissedError = useFailedRead(dismissedThreadsQuery(doneLabels).queryKey)?.error;
  const answersError = useFailedRead(myAnswersQuery(doneLabels).queryKey)?.error;
  const checkInsError = useFailedRead(checkInThreadsQuery().queryKey)?.error;
  const principal = useQuery(whoAmIQuery()).data;
  const human = isHuman(principal);
  const reads = human && !asksOnly;
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: reads && show === "inbox",
  });
  const checkInThreads = useQuery({
    ...checkInThreadsQuery(),
    enabled: human && !asksOnly && show === "inbox" && checkIns,
  });
  const done = show === "done";
  const readsDone = reads && done;
  const dismissed = useInfiniteQuery({ ...dismissedThreadsQuery(doneLabels), enabled: readsDone });
  const answers = useInfiniteQuery({ ...myAnswersQuery(doneLabels), enabled: readsDone });
  const pages = dismissed.data?.pages;
  const answerPages = answers.data?.pages;
  const { marks, marksRetry } = useQueries({
    combine: marksByAnswer,
    queries: (readsDone ? (answerPages ?? []) : []).map((page) => {
      const askIds = [...new Set((page.rows ?? []).map((row) => row.ask_id))].sort();
      return { ...myAgreementsQuery(askIds), enabled: askIds.length > 0 };
    }),
  });
  const paged = useMemo(() => pages?.flatMap((page) => page.rows ?? []), [pages]);
  const answered = useMemo(() => answerPages?.flatMap((page) => page.rows ?? []), [answerPages]);
  const carriesLabels =
    (paged ?? []).some((row) => rowLabelsOf(row) !== undefined) ||
    (answered ?? []).some((row) => rowLabelsOf(row) !== undefined);
  useEffect(() => {
    if (carriesLabels) setLabelsServed(true);
  }, [carriesLabels]);
  const doneRead = useMemo(() => {
    if (!readsDone) return undefined;
    if (paged === undefined && dismissedError === undefined) return undefined;
    if (answered === undefined && answersError === undefined) return undefined;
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
    answersError,
    dismissed.hasNextPage,
    dismissedError,
    keptAt,
    paged,
    readsDone,
  ]);
  const inboxRows = useMemo(
    () =>
      threads.data === undefined || (checkIns && checkInThreads.data === undefined)
        ? undefined
        : withCheckInRows(
            threads.data.rows ?? NO_THREADS,
            checkIns ? checkInThreads.data : undefined
          ).map((thread): InboxListRow => ({ kind: "thread", thread })),
    [checkIns, checkInThreads.data, threads.data]
  );
  const read = done ? doneRead?.rows : inboxRows;
  const held = checkIns ? `${show} check-ins` : show;
  const adoptedRows = useMotionHold(read, listRef, { of: held });
  const checkInsRefused = checkIns && checkInsError !== undefined;
  const readRefused =
    reads && (done ? dismissedError !== undefined : threadsError !== undefined || checkInsRefused);
  const fetched = done
    ? (dismissed.isFetched || dismissed.isError) && (answers.isFetched || answers.isError)
    : threads.isFetched && (!checkIns || checkInThreads.isFetched);
  const behind = doneRead?.behind;
  const unread = behind !== undefined;
  const outcome = useMemo<ThreadOutcome | undefined>(
    () =>
      read === undefined && !fetched && !readRefused
        ? undefined
        : {
            labels: done ? doneLabels : NO_LABELS,
            more: unread,
            ready: fetched,
            refused: readRefused,
            rows: read,
          },
    [done, doneLabels, read, fetched, readRefused, unread]
  );
  const committedOutcome = useRef<ThreadOutcome | undefined>(undefined);
  const shownOutcome = useMotionHold(
    read !== adoptedRows ? committedOutcome.current : outcome,
    listRef,
    { of: held }
  );
  useLayoutEffect(() => {
    committedOutcome.current = shownOutcome;
  }, [shownOutcome]);
  const listed = asksOnly ? NO_ROWS : (shownOutcome?.rows ?? NO_ROWS);
  const more = behind === "answers" ? answers : dismissed;
  const ready = !reads || shownOutcome?.ready === true;
  const rowsRead: RowsRead = {
    failed: readRefused || (readsDone && answersError !== undefined),
    more: reads && shownOutcome?.more === true,
    reading: !ready,
  };
  return {
    adopting: read !== adoptedRows || outcome !== shownOutcome,
    answered: asksOnly || (principal !== undefined && !human) || shownOutcome?.rows !== undefined,
    answersError: readsDone ? answersError : undefined,
    answersRetry: retryOf([answers], answersError),
    dismissedError: readsDone ? dismissedError : undefined,
    dismissedRetry: retryOf([dismissed], dismissedError),
    labelsSent: shownOutcome?.labels ?? NO_LABELS,
    asOf: done ? pages?.[0]?.as_of : threads.data?.as_of,
    marks,
    marksRetry,
    ready,
    refused: reads && shownOutcome?.refused === true,
    rows: listed,
    rowsRead,
    nextCursor:
      unread && read === shownOutcome?.rows && !more.isFetching
        ? behind === "answers"
          ? `answers:${answerPages?.at(-1)?.offset ?? 0}`
          : (pages?.at(-1)?.next_cursor ?? undefined)
        : undefined,
    showMore: unread ? () => more.fetchNextPage() : undefined,
    showingMore: done && more.isFetchingNextPage,
  };
}
