/**
 * A thread read a page of replies at a time (dispatch://INFRA-6935, S10): a read of one thread
 * under `replies_limit` answers its newest replies, how many stand before them
 * (`replies_remaining`) and the position the page before them is read from (`replies_before`).
 * The first page is its host's own read. Each earlier page is read only when the reader asks for
 * it (`EarlierReplyPages.read`), 200 replies at a time, as root R40 pages comments, so no list a
 * thread draws grows without bound at its open (the architect's ruling,
 * dispatch://INFRA-6935/comment/93ab8745-d00b-4586-94f0-44693e6985f2).
 */
import { MAX_REPLY_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { type QueryKey, useQueries, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import type { Actor } from "../../api/types";

/** How many replies one page of a thread holds: the server's most, root R40's 200. */
export const REPLIES_PAGE = MAX_REPLY_PAGE_LIMIT;

/** One page of a thread's replies, as a read of one thread answers it under `replies_limit`. A
 *  read a build from before S10 answered holds every reply and none of the three members. */
export interface ReplyPage<Reply> {
  readonly replies: readonly Reply[] | null;
  readonly replies_before?: string;
  readonly replies_remaining?: number;
  /** The author of each entry a reply of the page answers that the page does not hold. */
  readonly reply_parents?: Readonly<Record<string, Actor>>;
}

/** The read of one earlier page, from the position `before` an earlier page answered. */
export interface ReplyPageRead<Page> {
  readonly queryKey: QueryKey;
  readonly queryFn: () => Promise<Page>;
  readonly staleTime?: number;
}

/** What the earlier pages a reader asked for hold. */
export interface EarlierReplyPages<Reply> {
  /** The replies of every earlier page read, oldest first, each older than the first page's. */
  readonly replies: readonly Reply[];
  /** How many replies stand before every reply read: the last page's `replies_remaining`. */
  readonly remaining: number;
  /** The author of each parent a reply read answers, by its id, from the first page and every
   *  earlier page read (content REC-8's "in reply to ‹name›"), where no page read holds it. */
  readonly parents: Readonly<Record<string, Actor>>;
  /** Reads the next page of earlier replies; nothing while one is out or none stands before. */
  readonly read: () => void;
  /** Whether a page read is out. */
  readonly reading: boolean;
}

/** The pages a join was made from (`first` and each earlier page, as the query cache holds them),
 *  and what it made. */
interface Joined<Reply> {
  readonly first: ReplyPage<Reply> | undefined;
  readonly pages: readonly ReplyPage<Reply>[];
  readonly parents: Readonly<Record<string, Actor>>;
  readonly replies: readonly Reply[];
}

/**
 * The earlier pages of a thread whose newest page is `first`, each read by `readOf` from the
 * position the page above it answered, and none before the reader asks (`read`). Each page the
 * reader has asked for is read again from the position the page above it answers now, so when a
 * write moves the first page, the pages under it follow it with no reply missed or read twice.
 */
export function useEarlierReplyPages<Reply>(
  first: ReplyPage<Reply> | undefined,
  readOf: (before: string) => ReplyPageRead<ReplyPage<Reply>>
): EarlierReplyPages<Reply> {
  const queryClient = useQueryClient();
  const [asked, setAsked] = useState(0);
  const reads: ReplyPageRead<ReplyPage<Reply>>[] = [];
  let above: ReplyPage<Reply> | undefined = first;
  while (
    reads.length < asked &&
    (above?.replies_remaining ?? 0) > 0 &&
    above?.replies_before !== undefined
  ) {
    const read = readOf(above.replies_before);
    reads.push(read);
    above = queryClient.getQueryData<ReplyPage<Reply>>(read.queryKey);
  }
  const results = useQueries({ queries: reads });
  const pages = results.flatMap((result) => (result.data === undefined ? [] : [result.data]));
  const reading = results.some((result) => result.isFetching || result.data === undefined);
  const remaining = (pages.at(-1) ?? first)?.replies_remaining ?? 0;
  // The replies and the parents as they were last joined, while the first page and each earlier
  // page are the objects they were joined from: the query cache gives a page a new object when
  // its answer changes (a new reply, a page read again after one), so a host's memo of them holds
  // until then (`AskCard`'s mark), and no page drawn is a stale one.
  const joined = useRef<Joined<Reply> | undefined>(undefined);
  let kept = joined.current;
  if (
    kept === undefined ||
    kept.first !== first ||
    kept.pages.length !== pages.length ||
    kept.pages.some((page, at) => page !== pages[at])
  ) {
    const parents: Record<string, Actor> = {};
    for (const page of [first, ...pages]) Object.assign(parents, page?.reply_parents);
    kept = {
      first,
      pages,
      parents,
      replies: [...pages].reverse().flatMap((page) => page.replies ?? []),
    };
    joined.current = kept;
  }
  return {
    parents: kept.parents,
    read: () => {
      if (reading || remaining === 0) return;
      setAsked(reads.length + 1);
    },
    reading,
    remaining,
    replies: kept.replies,
  };
}
