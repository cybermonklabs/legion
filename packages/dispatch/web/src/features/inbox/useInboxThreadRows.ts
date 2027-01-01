import type { MarkV2 } from "@legion/contracts/dispatch-api-v2";
import {
  type QueryClient,
  useInfiniteQuery,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type RefObject, useLayoutEffect, useMemo, useRef } from "react";

import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAgreementsKey,
  myAgreementsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import type { MyReplyRow } from "../../api/types";
import { isHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import { doneRows } from "./done";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

const NO_THREADS: readonly MyReplyRow[] = [];
const NO_ROWS: readonly InboxListRow[] = [];

export interface DoneMarks {
  readonly byEvent: ReadonlyMap<number, MarkV2>;
  readonly error: Error | undefined;
  readonly known: boolean;
}

const NO_MARKS: DoneMarks = { byEvent: new Map(), error: undefined, known: true };

interface RetriedRead {
  readonly fetchStatus: string;
  readonly refetch: () => Promise<unknown>;
}

function retryOf(reads: readonly RetriedRead[]): ReadRetry {
  return {
    onRetry: () => Promise.all(reads.map((read) => read.refetch())),
    retrying: reads.some((read) => read.fetchStatus !== "idle"),
  };
}

const NO_RETRY = retryOf([]);

function marksByAnswer(
  results: readonly (RetriedRead & {
    readonly data?: readonly MarkV2[];
    readonly error: Error | null;
  })[]
): { readonly marks: DoneMarks; readonly marksRetry: ReadRetry } {
  if (results.length === 0) return { marks: NO_MARKS, marksRetry: NO_RETRY };
  const byEvent = new Map<number, MarkV2>();
  let error: Error | undefined;
  let known = true;
  for (const result of results) {
    for (const mark of result.data ?? []) {
      if (mark.agreed === true && mark.through_token === undefined) {
        byEvent.set(Number(mark.id), mark);
      }
    }
    if (result.error !== null) error ??= result.error;
    if (result.data === undefined && (result.error !== null || result.fetchStatus !== "idle")) {
      known = false;
    }
  }
  return {
    marks: { byEvent, error, known },
    marksRetry: retryOf(results.filter((result) => result.error !== null)),
  };
}

function heldAgreements(
  client: QueryClient,
  answerEventIds: readonly number[]
): readonly MarkV2[] | undefined {
  const reads = client
    .getQueriesData<readonly MarkV2[]>({ queryKey: myAgreementsKey })
    .flatMap(([, marks]) => (marks === undefined ? [] : [marks]));
  if (reads.length === 0) return undefined;
  return reads.flat().filter(({ id }) => answerEventIds.includes(Number(id)));
}

export interface ReadRetry {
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
  const queryClient = useQueryClient();
  const threadsError = useFailedRead(inboxThreadsQuery().queryKey)?.error;
  const dismissedError = useFailedRead(dismissedThreadsQuery().queryKey)?.error;
  const answersError = useFailedRead(myAnswersQuery().queryKey)?.error;
  const principal = useQuery(whoAmIQuery()).data;
  const human = isHuman(principal);
  const reads = human && !asksOnly;
  const threads = useQuery({
    ...inboxThreadsQuery(),
    enabled: reads && show === "inbox",
  });
  const done = show === "done";
  const readsDone = reads && done;
  const dismissed = useInfiniteQuery({ ...dismissedThreadsQuery(), enabled: readsDone });
  const answers = useInfiniteQuery({ ...myAnswersQuery(), enabled: readsDone });
  const pages = dismissed.data?.pages;
  const answerPages = answers.data?.pages;
  const { marks, marksRetry } = useQueries({
    combine: marksByAnswer,
    queries: (readsDone ? (answerPages ?? []) : []).map((page) => {
      const answerEventIds = (page.rows ?? [])
        .flatMap((row) => row.event_id ?? [])
        .sort((left, right) => left - right);
      return {
        ...myAgreementsQuery(answerEventIds),
        enabled: answerEventIds.length > 0,
        placeholderData: () => heldAgreements(queryClient, answerEventIds),
      };
    }),
  });
  const paged = useMemo(() => pages?.flatMap((page) => page.rows ?? []), [pages]);
  const answered = useMemo(() => answerPages?.flatMap((page) => page.rows ?? []), [answerPages]);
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
      threads.data === undefined
        ? undefined
        : (threads.data.rows ?? NO_THREADS).map(
            (thread): InboxListRow => ({ kind: "thread", thread })
          ),
    [threads.data]
  );
  const read = done ? doneRead?.rows : inboxRows;
  const adoptedRows = useMotionHold(read, listRef, { of: show });
  const readRefused = reads && (done ? dismissedError : threadsError) !== undefined;
  const fetched = done
    ? (dismissed.isFetched || dismissed.isError) && (answers.isFetched || answers.isError)
    : threads.isFetched;
  const behind = doneRead?.behind;
  const unread = behind !== undefined;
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
    answersRetry: retryOf([answers]),
    dismissedError: readsDone ? dismissedError : undefined,
    dismissedRetry: retryOf([dismissed]),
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
