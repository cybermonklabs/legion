import type { UseQueryResult } from "@tanstack/react-query";

/**
 * What each count Dashboard draws waits for: the reads it is made from, and how they stand. Pure:
 * it reads what a read's query answers and draws nothing. While any of a count's reads has not
 * answered, the count's place draws the line that names the reads still out, and no number; a
 * read that failed draws the line that says so, with its Retry (`CountWaitLine.tsx`); once every
 * read has answered, an empty answer among them, the count is drawn, and it stays drawn while its
 * reads are read again.
 */

/** A read Dashboard's counts are made from, by the key the word list names it under
 *  (`VIEW_LOADING_LINES.dashboard`): the reader's identity (`/auth/whoami`), the issue, its open
 *  asks, its decisions, which checks serve each statement, the reader's unread threads of the
 *  issue, the comments of the decisions document that hold the Changes, and the checks'
 *  results. */
export type DashboardRead =
  | "viewer"
  | "issue"
  | "asks"
  | "decisions"
  | "coverage"
  | "replies"
  | "changes"
  | "results";

/** A read as its TanStack query answers it: the fields its standing is made from. */
export type QueryRead = Pick<
  UseQueryResult<unknown, unknown>,
  "data" | "errorUpdateCount" | "isFetching" | "refetch"
>;

/** How one read stands for the counts made from it: `answered` once the read holds an answer,
 *  which it keeps while it is read again and after a read again that failed; `failed` once it has
 *  failed with no answer held, which it stays while its Retry reads it again and until it
 *  answers, with what its line draws its Retry from; `out` while it has neither answered nor
 *  failed. */
type ReadStanding =
  | { readonly state: "answered" | "out" }
  | {
      readonly state: "failed";
      /** The read's own count of failures (`errorUpdateCount`), which keys its line's alert, so
       *  a screen reader says each failure again. */
      readonly failure: number;
      /** Whether the read runs again (`isFetching`), as after a press of its Retry: its Retry
       *  reads busy meanwhile. */
      readonly retrying: boolean;
      /** Reads that read alone again (the query's `refetch`), and nothing else. */
      readonly retry: () => void;
    };

/** A read that stands failed. */
type FailedStanding = Extract<ReadStanding, { readonly state: "failed" }>;

const ANSWERED: ReadStanding = { state: "answered" };
const OUT: ReadStanding = { state: "out" };

/** How `query` stands (`ReadStanding`). Its state is read first, and the fields of a failed read
 *  only for a failed read: a query's result tracks the fields its observer reads, so a read again
 *  of an answered read draws Dashboard nothing anew. A read that runs again after a failure holds
 *  no error while it runs (TanStack Query's `pending` status), so its failures are counted, not
 *  its error read: one that has failed (`errorUpdateCount`) and holds no answer stands failed. */
export function readStanding(query: QueryRead): ReadStanding {
  if (query.data !== undefined) return ANSWERED;
  if (query.errorUpdateCount === 0) return OUT;
  return {
    failure: query.errorUpdateCount,
    retry: () => void query.refetch(),
    retrying: query.isFetching,
    state: "failed",
  };
}

/** How each of Dashboard's reads stands. */
export type ReadStandings = Readonly<Record<DashboardRead, ReadStanding>>;

/** A read that failed, which its count's place says with its Retry. */
interface FailedCountRead {
  readonly read: DashboardRead;
  readonly standing: FailedStanding;
}

/** What a count's place draws: the count, the line that names the reads still out, in the
 *  count's order, or the line of each read that failed, in that order. */
export type CountWait =
  | { readonly kind: "drawn" }
  | { readonly kind: "loading"; readonly reads: readonly DashboardRead[] }
  | { readonly kind: "failed"; readonly reads: readonly FailedCountRead[] };

/** A count whose reads have all answered. */
export const COUNT_DRAWN: CountWait = { kind: "drawn" };

/** What a count made from `reads`, in the count's order, draws over `standings`: the failed
 *  reads where any failed, else the reads still out where any is, else the count. */
export function countWait(reads: readonly DashboardRead[], standings: ReadStandings): CountWait {
  const failed = reads.flatMap((read): FailedCountRead[] => {
    const standing = standings[read];
    return standing.state === "failed" ? [{ read, standing }] : [];
  });
  if (failed.length > 0) return { kind: "failed", reads: failed };
  const out = reads.filter((read) => standings[read].state === "out");
  return out.length > 0 ? { kind: "loading", reads: out } : COUNT_DRAWN;
}
