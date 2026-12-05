import {
  type UseQueryResult,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import {
  advancesIssuePagesQuery,
  advancesIssuesQuery,
  ISSUE_PAGES_READ_AGAIN,
  issueQuery,
  issuesOfPages,
  missesAnIssue,
  projectIssuesQuery,
} from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import { claimIsTakeable } from "../issue/ClaimChip";
import { useAgentText } from "../refs/AgentName";
import type { AgentRegistry } from "../refs/agent-registry";
import { openIssueStatuses } from "./board-model";
import { buildItems, type EpicAncestor, isEpic } from "./issues-table-model";

/** How many parent reads the ancestry walk keeps in flight. A project that has been running a
 *  while has many closed parents, and one table load must not be a burst of detail reads. */
const PARENT_READS_IN_FLIGHT = 8;

/**
 * What a table lists. A project's table lists that project's issues; a scoped table lists the
 * issues that advance one priority, where `advances` is the priority node's id and the server
 * narrows the listing by it (`GET /api/v1/issues?advances=<id>`). A priority belongs to no
 * project, so a scoped table lists the work of every project and stands on none of them: it
 * can make no write that names a project, and it offers none (`issues-table-actions.ts`).
 */
export type IssueListing = { readonly project: string } | AdvancesListing;

/**
 * The issues of every project the server narrows by what they advance: one priority's id, or
 * `none` for the work that advances no live priority and `any` for the work that advances one.
 * `statuses`, where it is set, is the whole of what the listing holds - the issues standing in
 * one of those statuses, which is how the priorities page asks for each of its two faults (see
 * `answeredWhole` for when its open read is every row of it). `own` keeps the issues whose own
 * row names what they advance, and leaves out those that inherit it from an issue above them.
 * `moved` asks for the time each row standing in backlog or icebox was moved there and who moved
 * it.
 */
export type AdvancesListing = {
  readonly advances: string;
  readonly own?: boolean;
  readonly statuses?: readonly string[];
  readonly moved?: boolean;
};

/**
 * Whether a listing's one open read (`open: true`) answers every row its table can show, so the
 * table never reads the closed issues beside it: a listing that names its statuses, every one of
 * them open. A listing whose statuses include `done` holds closed issues the open read leaves
 * out, and a project's listing, or a listing that names no status, holds every closed issue it
 * has: each of those reads the full listing once the reader lets closed issues through.
 */
export function answeredWhole(listing: IssueListing): boolean {
  return (
    "advances" in listing &&
    listing.statuses !== undefined &&
    listing.statuses.every((status) => (openIssueStatuses as readonly string[]).includes(status))
  );
}

/**
 * Whether a listing can hold an issue in Legion's queue, the one row a row's Start next acts on:
 * an issue is queued only while it stands in `todo` (`isQueued`), so a listing that names its
 * statuses without `todo` - each fault list of the priorities page - never holds one, and its
 * table draws no column for that action, which would stand empty on every row.
 */
export function listsQueued(listing: IssueListing): boolean {
  return (
    !("advances" in listing) || listing.statuses === undefined || listing.statuses.includes("todo")
  );
}

/**
 * Whether a table reads its listing a page at a time (`useIssuePages`) rather than whole:
 * - the work under one priority, a listing that names no statuses. It grows with the priority,
 *   and read whole the largest priority's open work took 254 ms at p90 in production
 *   (`c-both-plans-production`'s probe, dispatch://INFRA-5609);
 * - the work in flight under no priority, the priorities page's first fault list. Read whole on
 *   R1's corpus of production's counts it took 66 to 92 ms at p90 in the lab, over the 75 ms that
 *   stands for production's 200 (build Jobs `infra-5609-r5-lab-head-497wr`, `-head-g4qsc` and
 *   `-c1-8nrbl`).
 *
 * A project's listing is read whole, and so is the second fault list, the priority work parked in
 * backlog or icebox, which took 36 to 56 ms in the same runs.
 */
export function readsInPages(listing: IssueListing): listing is AdvancesListing {
  return "advances" in listing && (listing.statuses === undefined || listing.advances === "none");
}

/** What a table reads of its listing, whole or a page at a time, in the one shape it reads
 *  either in. */
export interface ListingRead {
  /** The rows read so far, in the order the server answers them, or undefined before the first
   *  answer. */
  readonly data: readonly IssueSummary[] | undefined;
  /** Whether the listing read has finished without a detected inconsistency: one whole answer,
   *  or a final page with the same total on every page and a matching unique-row count. A paged
   *  read is not a snapshot (`missesAnIssue`). */
  readonly allIn: boolean;
  /** How many rows the listing holds: the count the last page read carries, or the rows of a
   *  read whole. Undefined before the first answer. */
  readonly total: number | undefined;
  readonly isPending: boolean;
  /** Whether the read failed: the listing, a later page, or a paged read whose pages still failed
   *  the consistency check after `ISSUE_PAGES_READ_AGAIN` additional full reads. */
  readonly isError: boolean;
  /** Reads again what failed: the listing, or where a later page failed, that page and the pages
   *  after it. */
  readonly refetch: () => Promise<unknown>;
}

/** The listing a table that reads its listing whole hands the paged read, which it holds
 *  disabled, since hooks run in one order on every render: no listing has this id, and the read
 *  never asks for it (`useIssuePages`). */
const NO_PAGES: AdvancesListing = { advances: "" };

/**
 * An advances listing read a page at a time (`readsInPages`): the first page as soon as it
 * answers, in the server's order (lifecycle status, then rank), and each later page in the
 * background once the one before it is in, `ISSUE_PAGE_ROWS` rows each, until the count the pages
 * carry is reached. A page that fails stops the loading there, and `refetch` asks for it again.
 * The rows are each issue once (`issuesOfPages`): a row can move across a page edge between two
 * reads and appear twice. Pages that disagree on their totals, or whose unique rows do not
 * match the last total, fail the consistency check (`missesAnIssue`): every page is read again,
 * at most `ISSUE_PAGES_READ_AGAIN` times in a row, after which the read says it failed. Count
 * agreement is not a snapshot: a removal and an insertion between the same two page reads can
 * keep all the counts equal while a row is missed, which this check cannot detect.
 *
 * It is the one paged read of the priority page, which its table and its links out of the scope
 * both take, so the two share one set of requests, and of the priorities page's list of the work
 * in flight under no priority. It is built on TanStack's `useInfiniteQuery`
 * (`advancesIssuePagesQuery`, paged by `nextOffsetPage`, as `AnswersPage.tsx` and
 * `PersonPage.tsx` page theirs) until the shared loader of INFRA-6727's design reads every growing
 * list: INFRA-7695 (dispatch://INFRA-7695) replaces this read, behind this answer, with no change
 * to what either page does with it. `listing` undefined holds the read disabled.
 */
export function useIssuePages(
  listing: AdvancesListing | undefined,
  open: boolean,
  enabled = true
): ListingRead {
  const reads = enabled && listing !== undefined;
  const pages = useInfiniteQuery({
    ...advancesIssuePagesQuery(listing ?? NO_PAGES, open),
    enabled: reads,
    // A table whose listing is read whole holds this read unsubscribed, so nothing that marks the
    // issue listings stale draws that table again for a read it never takes.
    subscribed: listing !== undefined,
  });
  const { data, fetchNextPage, hasNextPage, isError, isFetching, isFetchNextPageError, refetch } =
    pages;
  const rows = useMemo(() => (data === undefined ? undefined : issuesOfPages(data.pages)), [data]);
  // Whether the final page is in and the pages fail the consistency check.
  const missed =
    data !== undefined && rows !== undefined && !hasNextPage && missesAnIssue(data.pages, rows);
  // How many times in a row this listing was read again for a detected inconsistency, held by
  // its name so that another listing starts from none.
  const name = listing === undefined ? "" : `${listingName(listing)} ${open}`;
  const [readAgain, setReadAgain] = useState({ name, times: 0 });
  const times = readAgain.name === name ? readAgain.times : 0;
  const givenUp = missed && times >= ISSUE_PAGES_READ_AGAIN;
  // The next page, once nothing of this read is out: never two of its requests at once, so each
  // page is a read of its own, and a refresh of the pages it holds finishes before the next one.
  // Once the final page is in, every page again where the consistency check fails. Every reader
  // of the read runs this, and `cancelRefetch: false` answers a second ask with the fetch the
  // first started rather than cancelling it.
  useEffect(() => {
    if (!reads || isFetching) return;
    if (hasNextPage) {
      if (!isFetchNextPageError) void fetchNextPage({ cancelRefetch: false });
    } else if (!missed) {
      if (times > 0) setReadAgain({ name, times: 0 });
    } else if (!isError && times < ISSUE_PAGES_READ_AGAIN) {
      setReadAgain({ name, times: times + 1 });
      void refetch({ cancelRefetch: false });
    }
  }, [
    reads,
    hasNextPage,
    isError,
    isFetching,
    isFetchNextPageError,
    fetchNextPage,
    missed,
    name,
    refetch,
    times,
  ]);
  return {
    data: rows,
    allIn: data !== undefined && !hasNextPage && !missed,
    total: data?.pages.at(-1)?.total,
    isPending: pages.isPending,
    isError: isError || givenUp,
    refetch: () =>
      data !== undefined && hasNextPage ? fetchNextPage({ cancelRefetch: false }) : refetch(),
  };
}

/** A read of a listing whole, in the shape a paged read answers (`ListingRead`). */
function wholeRead(read: UseQueryResult<IssueSummary[]>): ListingRead {
  return {
    data: read.data,
    allIn: read.data !== undefined,
    total: read.data?.length,
    isPending: read.isPending,
    isError: read.isError,
    refetch: read.refetch,
  };
}

/** One read of a table's listing, its open issues alone (`open`) or every issue: whole, or a page
 *  at a time where the listing is read in pages (`readsInPages`). */
function useListingRead(listing: IssueListing, open: boolean, enabled: boolean): ListingRead {
  const paged = readsInPages(listing) ? listing : undefined;
  const whole = useQuery({
    ...("project" in listing
      ? projectIssuesQuery(listing.project, [], open)
      : advancesIssuesQuery(listing, open)),
    enabled: enabled && paged === undefined,
  });
  const pages = useIssuePages(paged, open, enabled);
  return paged === undefined ? wholeRead(whole) : pages;
}

/** The name what a table keeps of its listing is held under: the ancestry it walked and the
 *  action a reload interrupted. Two listings of different rows never share one. */
export const listingName = (listing: IssueListing): string =>
  "project" in listing
    ? listing.project
    : [
        `advances:${listing.advances}`,
        ...(listing.own ? ["own"] : []),
        ...(listing.statuses ?? []),
      ].join(":");

/**
 * One project's issues as the table shows them - or, under a scope, every project's issues that
 * advance one priority: the open listing, the full one once the reader lets closed issues
 * through, and the parents neither listing carries, so every row knows which epic it belongs to.
 *
 * Two reads, never three, each whole or a page at a time (`useListingRead`). The open-only
 * listing stops once the full one has answered, so a live event refetches one listing. The
 * ancestry walk has a key of its own, outside the listing's,
 * and reads each parent with no staleness of its own. Nothing observes
 * `["issue", key]`, so an event on a parent only marks it stale: this query runs again when the
 * set of missing parents changes — a parent that joins the listing, a row whose parent changes —
 * and on the whole-cache refresh after a reconnect. Until one of those happens, or the page is
 * reloaded, a closed parent renamed somewhere else keeps the title it was read with. A paged
 * listing's walk waits for its last page: a parent on a later page is no missing parent, and
 * walking each page's would read it once for nothing.
 */
export function useIssueTableItems(
  listing: IssueListing,
  { wantsDone, registry }: { wantsDone: boolean; registry: AgentRegistry }
) {
  const queryClient = useQueryClient();
  const text = useAgentText();
  // Scoped, the listing is the priority's own, which names no project: a priority belongs to
  // none, so the work under it is every project's. A listing its open read answers whole never
  // asks for this one (`answeredWhole`, which `IssuesTable` reads).
  const everyIssue = useListingRead(listing, false, wantsDone);
  const doneLoaded = wantsDone && everyIssue.data !== undefined;
  const openIssues = useListingRead(listing, true, !doneLoaded);
  const issues = doneLoaded ? everyIssue : openIssues;
  const listingError =
    wantsDone && everyIssue.isError ? everyIssue : issues.isError ? issues : undefined;
  const all = useMemo(() => issues.data ?? [], [issues.data]);
  const missingParents = useMemo(() => {
    const keys = new Set(all.map((issue) => issue.key));
    return [
      ...new Set(
        all.flatMap((issue) => (issue.parent && !keys.has(issue.parent) ? [issue.parent] : []))
      ),
    ];
  }, [all]);
  const ancestry = useQuery({
    queryKey: ["issue-ancestors", listingName(listing), ...missingParents],
    enabled: missingParents.length > 0 && issues.allIn,
    retry: false,
    queryFn: async () => {
      const known = new Map<string, EpicAncestor>(all.map((issue) => [issue.key, issue]));
      const ancestors: EpicAncestor[] = [];
      // A parent this reader cannot read — deleted, or in a project they are not in — costs
      // its own rows their epic and nothing else: the walk keeps every ancestor it did read,
      // and stops asking for the one that failed.
      const unreadable = new Set<string>();
      for (;;) {
        const missing = [
          ...new Set(
            [...known.values()].flatMap((issue) =>
              issue.parent && !known.has(issue.parent) && !unreadable.has(issue.parent)
                ? [issue.parent]
                : []
            )
          ),
        ];
        if (missing.length === 0) return { ancestors, unreadable: [...unreadable] };
        for (let from = 0; from < missing.length; from += PARENT_READS_IN_FLIGHT) {
          const slice = missing.slice(from, from + PARENT_READS_IN_FLIGHT);
          const answers = await Promise.allSettled(
            slice.map((key) => queryClient.fetchQuery({ ...issueQuery(key), staleTime: Infinity }))
          );
          answers.forEach((answer, index) => {
            const key = slice[index];
            if (answer.status === "fulfilled") {
              known.set(answer.value.key, answer.value);
              ancestors.push(answer.value);
            } else if (key !== undefined) unreadable.add(key);
          });
        }
      }
    },
  });
  const epics = useMemo(() => all.filter(isEpic), [all]);
  const allItems = useMemo(
    () =>
      buildItems(
        all,
        text.label,
        ancestry.data?.ancestors,
        (issue) => issue.claim === null || claimIsTakeable(issue.claim, registry)
      ),
    [all, text, ancestry.data, registry]
  );
  return {
    all,
    allItems,
    ancestry,
    doneLoaded,
    epics,
    everyIssue,
    issues,
    listingError,
    missingParents,
  };
}
