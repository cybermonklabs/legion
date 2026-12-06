import { useInfiniteQuery, useQueries, useQuery } from "@tanstack/react-query";
import { type RefObject, useMemo } from "react";

import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myAgreementsQuery,
  myAnswersQuery,
} from "../../api/queries";
import type { MyAgreementRow, MyReplyRow } from "../../api/types";
import { useIsHuman } from "../../hooks/useIsHuman";
import type { InboxShow } from "../refs/routes";
import { doneRows } from "./done";
import type { InboxListRow } from "./list-row";
import { useMotionHold } from "./motion-hold";

/** The Inbox read's answer where it holds no thread, which the route sends as `rows: null`: one
 *  array, so the motion hold is handed the same one on every render. */
const NO_THREADS: readonly MyReplyRow[] = [];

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
  readonly rows: readonly InboxListRow[];
  /** Reads the next page of Done, of whichever of its two reads is behind, or undefined where
   *  there is none to read: the Inbox's own list is unpaged, and Done's reads are at their
   *  ends. */
  readonly showMore: (() => void) | undefined;
  /** Whether the page **Show more** asks for is already on its way. */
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

/**
 * The reader's own threads as Inbox rows: the unpaged read of their Inbox, or Done - the paged
 * read of what they have dismissed out of it and the paged read of the asks they answered or
 * replied to (`doneRows`), with their Agree marks - and the pointer hold over whichever is showing.
 *
 * A thread stays in the Inbox, read or not, until it is dismissed, so the Inbox read answers for
 * every row the list draws and reading one takes nothing away. The Dismissed read answers newest
 * dismissal first, `INBOX_DISMISSED_PAGE` rows at a time, and the answers read newest first, 50 at
 * a time; **Show more** reads the next page of whichever is behind.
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
  // The reader's own threads, in one unpaged read. The route needs the `person` scope, which a
  // signed-in browser holds, so the list only asks once the sign-in read says the principal is a
  // user; neither read is made for the view that is not showing.
  const human = useIsHuman();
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
  // A refetch can land while a pointer travels between rows; adopt it once that pointer settles.
  const adopted = useMotionHold(read, listRef);
  const reads = human && !asksOnly;
  const behind = doneRead?.behind;
  const more = behind === "answers" ? answers : dismissed;
  return {
    answered: asksOnly || adopted !== undefined,
    answersError: done && answers.isError ? answers.error : undefined,
    dismissedError: done && dismissed.isError ? dismissed.error : undefined,
    // The mark of the read these rows came from: Done's is its dismissed read's first page's, the
    // one snapshot that read's cursor walks on from, which a Move to Inbox of the whole narrowing
    // carries.
    asOf: done ? pages?.[0]?.as_of : threads.data?.as_of,
    marks,
    // A settled read whose rows the hold still keeps back is not ready: the hold's first value
    // is the `undefined` from before the read landed. A read that answered no rows at all (`rows:
    // null`) has nothing to keep back.
    ready:
      !reads ||
      (done
        ? (dismissed.isFetched || dismissed.isError) &&
          (answers.isFetched || answers.isError) &&
          ((dismissed.isError && answers.isError) || adopted !== undefined)
        : threads.isFetched && (threads.isError || read === undefined || adopted !== undefined)),
    rows: asksOnly ? [] : (adopted ?? []),
    showMore: done && behind !== undefined ? () => void more.fetchNextPage() : undefined,
    showingMore: done && more.isFetchingNextPage,
  };
}
