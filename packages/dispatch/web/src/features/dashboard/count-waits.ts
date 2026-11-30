import type { UseQueryResult } from "@tanstack/react-query";

/**
 * What each count Dashboard draws waits for (dispatch://INFRA-6626/spec#b-r-dashboard-waits, R2):
 * the reads it is made from, and how they stand. Pure: it reads what a read's query answers and
 * draws nothing. While any of a count's reads has not answered, the count's place draws the line
 * that names the reads still out, and no number; a read that failed draws the line that says so,
 * with its Retry (`CountWaitLine.tsx`); once every read has answered, an empty answer among them,
 * the count is drawn, and it stays drawn while its reads are read again.
 *
 * Children done reads the issue read alone, which has answered wherever the tiles are drawn
 * (`DashboardTab.tsx`), so it waits for none (`tiles.ts`'s `TILE_READS`).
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
  "data" | "errorUpdateCount" | "isError" | "isFetching" | "refetch"
>;

/** How one read stands for the counts made from it. */
export interface ReadStanding {
  /** `answered` once the read holds an answer, which it keeps while it is read again and after a
   *  read again that failed; `failed` where it failed before it first answered; `out` while its
   *  first answer has not come. */
  readonly state: "answered" | "failed" | "out";
  /** Reads that read alone again (the query's `refetch`), and nothing else. */
  readonly retry: () => void;
  /** Whether the failed read runs again (`isFetching`), while its Retry reads busy. Like
   *  `failure`, it carries meaning for a failed read alone: for any other it is false, and the
   *  query's field is not read, so a read again of an answered read draws Dashboard nothing
   *  anew. */
  readonly retrying: boolean;
  /** The failed read's own count of failures (`errorUpdateCount`), which keys its line's alert,
   *  so a screen reader says each failure again. It carries meaning for a failed read alone: for
   *  any other it is 0, and the query's field is not read. */
  readonly failure: number;
}

/** How `query` stands (`ReadStanding`). Its state is read first, and the fields of a failed read
 *  only for a failed read: a query's result tracks the fields its observer reads. */
export function readStanding(query: QueryRead): ReadStanding {
  const state = query.data !== undefined ? "answered" : query.isError ? "failed" : "out";
  const failed = state === "failed";
  return {
    failure: failed ? query.errorUpdateCount : 0,
    retry: () => void query.refetch(),
    retrying: failed && query.isFetching,
    state,
  };
}

/** How each of Dashboard's reads stands. */
export type ReadStandings = Readonly<Record<DashboardRead, ReadStanding>>;

/** A read that failed, which its count's place says with its Retry. */
export interface FailedCountRead {
  readonly read: DashboardRead;
  readonly standing: ReadStanding;
}

/** What a count's place draws: the count, the line that names the reads still out, in the
 *  count's order, or the line of each read that failed, in that order. */
export type CountWait =
  | { readonly kind: "drawn" }
  | { readonly kind: "loading"; readonly reads: readonly DashboardRead[] }
  | { readonly kind: "failed"; readonly reads: readonly FailedCountRead[] };

/** A count whose reads have all answered. */
export const COUNT_DRAWN: CountWait = { kind: "drawn" };

/** What a count made from `reads`, in R2's order, draws over `standings`: the failed reads
 *  where any failed, else the reads still out where any is, else the count. */
export function countWait(reads: readonly DashboardRead[], standings: ReadStandings): CountWait {
  const failed = reads.filter((read) => standings[read].state === "failed");
  if (failed.length > 0) {
    return {
      kind: "failed",
      reads: failed.map((read) => ({ read, standing: standings[read] })),
    };
  }
  const out = reads.filter((read) => standings[read].state === "out");
  return out.length > 0 ? { kind: "loading", reads: out } : COUNT_DRAWN;
}

/** The six reads Waiting on you is made from on every issue (`useWaitingItems`). */
const WAITING_READS: readonly DashboardRead[] = [
  "viewer",
  "issue",
  "asks",
  "decisions",
  "coverage",
  "replies",
];

/** The six, then the comments of the decisions document, which hold the Changes. */
const WAITING_READS_WITH_CHANGES: readonly DashboardRead[] = [...WAITING_READS, "changes"];

/** The reads Waiting on you is made from: the six, then the comments of the decisions document
 *  where the issue has one (`decisionsDocument`, as `decisionsDocumentId` names it), since until
 *  they answer no decision is an item. */
export function waitingReads(decisionsDocument: string | undefined): readonly DashboardRead[] {
  return decisionsDocument === undefined ? WAITING_READS : WAITING_READS_WITH_CHANGES;
}
