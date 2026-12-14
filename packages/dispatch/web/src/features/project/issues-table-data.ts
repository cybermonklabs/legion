import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { issueListingQuery, issueQuery, listingFirstPageQuery } from "../../api/queries";
import { drawsFailure } from "../../api/read-failure";
import {
  INTERACTIVE_READ,
  promoteFetchOutOf,
  readContextOf,
  readingAs,
} from "../../api/read-purpose";
import { useReadRetry } from "../../api/read-retry";
import type { IssueSummary } from "../../api/types";
import { claimIsTakeable } from "../issue/ClaimChip";
import { useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { openIssueStatuses } from "./board-model";
import { claimHolders } from "./issue-filters";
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
 * Whether a table draws its listing's first page while the listing's whole read is out
 * (`useListingRead`), rather than waiting for the whole read alone:
 * - the work under one priority, a listing that names no statuses: it grows with the priority,
 *   and its whole read answers too late for the page's first rows;
 * - the work in flight under no priority, the priorities page's first fault list, whose whole read
 *   is over the same bound.
 *
 * A project's listing is read whole alone, and so is the second fault list, the priority work
 * parked in backlog or icebox, whose whole read answers within the bound.
 */
export function readsInPages(listing: IssueListing): listing is AdvancesListing {
  return "advances" in listing && (listing.statuses === undefined || listing.advances === "none");
}

/** What a table reads of its listing (`useListingRead`). */
export interface ListingRead {
  /** The rows read so far, in the order the server answers them, or undefined before the first
   *  answer: the whole read's, else the first page's. */
  readonly data: readonly IssueSummary[] | undefined;
  /** Whether the whole listing is in: the whole read answered. While a table read in pages
   *  draws its first page alone, this is false. */
  readonly allIn: boolean;
  /** How many rows the listing holds: the rows of the whole read, else the count the first page
   *  carries. Undefined before the first answer. */
  readonly total: number | undefined;
  readonly isPending: boolean;
  /** Whether the whole read is drawn as failed (`drawsFailure`): it failed, once the client's own
   *  retries of it (`queryRetry`) are spent, and it stands failed while it is read again holding
   *  no answer, which TanStack draws as pending with its error cleared. So the failure and its
   *  Retry stay while an automatic refresh of it waits for the browser's budget of background
   *  starts. */
  readonly isError: boolean;
  /** How many fetches of the whole read have failed since it was made or reset: a listing with no
   *  row in yet stands failed by it (`standsFailed`). */
  readonly errorUpdateCount: number;
  /** Reads the listing again, the whole read, as the reader's Retry: it joins a read of it out
   *  and promotes it, so it waits for no background start (`useReadRetry`). */
  readonly retry: () => Promise<unknown>;
}

/**
 * One read of a table's listing, its open issues alone (`open`) or every issue. It reads the
 * listing whole (`issueListingQuery`). A listing read in pages (`readsInPages`) also reads its
 * first page (`listingFirstPageQuery`), but only while the whole read has not answered: the table
 * draws the first page as soon as it answers, in the server's order (lifecycle status, then rank),
 * and swaps to the whole list when the whole read answers. Until then `allIn` is false, and what
 * waits for it is `AllInContext`'s rule. Once the whole read holds the listing, nothing reads the
 * first page again: a refresh reads the whole read alone.
 *
 * The two reads mount together, so the page a person opened reads both for them: each starts in
 * the scope of the page's load (`initial`) or of the press or navigation that drew the table
 * (`interactive`), and neither waits for the browser's budget of background starts. A refresh
 * nobody asked for reads them in the background (`read-purpose.ts`).
 *
 * The priority page's table and its links out of the scope both take this read of the work under
 * the priority, so the two share one set of requests. The priorities page's table of the work in
 * flight under no priority reads its listing the same way. `enabled` false holds both reads.
 */
export function useListingRead(listing: IssueListing, open: boolean, enabled = true): ListingRead {
  const wholeRead = issueListingQuery(listing, open);
  const whole = useQuery({ ...wholeRead, enabled });
  const first = useInfiniteQuery({
    ...listingFirstPageQuery(listing, open),
    enabled: enabled && readsInPages(listing) && whole.data === undefined,
  });
  const { retry } = useReadRetry(whole, wholeRead.queryKey);
  const page = first.data?.pages[0];
  const rows = whole.data ?? page?.issues ?? undefined;
  const failed = drawsFailure(whole);
  return {
    data: rows,
    allIn: whole.data !== undefined,
    total: whole.data?.length ?? page?.total,
    isPending: rows === undefined && !failed,
    isError: failed,
    errorUpdateCount: whole.errorUpdateCount,
    retry,
  };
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
 * Two listing reads, never three (`useListingRead`), each one whole read with, where the listing
 * is read in pages, its first page beside it until the whole read answers. The open-only listing
 * stops once the full one has answered, so a live event refetches one listing. The ancestry walk
 * has a key of its own, outside the listing's, and reads each parent with no staleness of its own.
 * Nothing observes `["issue", key]`, so an event on a parent only marks it stale: this query runs
 * again when the set of missing parents changes — a parent that joins the listing, a row whose
 * parent changes — and on the whole-cache refresh after a reconnect. Until one of those happens,
 * or the page is reloaded, a closed parent renamed somewhere else keeps the title it was read
 * with. A paged listing's walk waits for its whole read: a parent beyond the first page is no
 * missing parent, and walking the first page's would read it once for nothing.
 *
 * `readsRegistry`: the Claimed by filter asks which claims have lapsed, so the registry read
 * names the claim holder of every listed issue, drawn or not (`registry`).
 */
export function useIssueTableItems(
  listing: IssueListing,
  { readsRegistry, wantsDone }: { readsRegistry: boolean; wantsDone: boolean }
) {
  const queryClient = useQueryClient();
  // Scoped, the listing is the priority's own, which names no project: a priority belongs to
  // none, so the work under it is every project's. A listing its open read answers whole never
  // asks for this one (`answeredWhole`, which `IssuesTable` reads).
  const everyIssue = useListingRead(listing, false, wantsDone);
  const doneLoaded = wantsDone && everyIssue.data !== undefined;
  const openIssues = useListingRead(listing, true, !doneLoaded);
  const issues = doneLoaded ? everyIssue : openIssues;
  // The listing drawn as failed, the full one before the one the table shows, and undefined while
  // neither is. Each listing's Retry is the reader's read of its whole read, which joins a read of
  // it out and promotes it (`ListingRead.retry`).
  const listingError =
    wantsDone && drawsFailure(everyIssue) ? everyIssue : drawsFailure(issues) ? issues : undefined;
  const all = useMemo(() => issues.data ?? [], [issues.data]);
  const text = useAgentText(all);
  const holders = useMemo(() => (readsRegistry ? claimHolders(all) : []), [all, readsRegistry]);
  const registry = useAgentRegistry({ sessions: holders }, readsRegistry);
  const missingParents = useMemo(() => {
    const keys = new Set(all.map((issue) => issue.key));
    return [
      ...new Set(
        all.flatMap((issue) => (issue.parent && !keys.has(issue.parent) ? [issue.parent] : []))
      ),
    ];
  }, [all]);
  const ancestryKey = ["issue-ancestors", listingName(listing), ...missingParents];
  const ancestry = useQuery({
    queryKey: ancestryKey,
    enabled: missingParents.length > 0 && issues.allIn,
    retry: false,
    queryFn: async (context) => {
      // Each parent is read by a fetch of its own issue's query, which reads for what this walk's
      // fetch reads for (`readingAs`): a walk a refresh started stays a background read to its
      // last parent, and one the page's load started stays its load.
      // A person's read that meets the walk, as its Retry does, meets the parents' reads too.
      // Each parent's fetch out is promoted with the walk, since its own wait for the budget would
      // hold the walk's answer. The parents read after that are the person's.
      const walk = readContextOf(context);
      const promoted = walk.query?.promoted;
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
          const promoteSlice = () => {
            for (const key of slice) promoteFetchOutOf(queryClient, issueQuery(key).queryKey);
          };
          promoted?.addEventListener("abort", promoteSlice, { once: true });
          const read = promoted?.aborted === true ? INTERACTIVE_READ : walk;
          const answers = await Promise.allSettled(
            slice.map((key) =>
              readingAs(queryClient, read, () =>
                queryClient.fetchQuery({ ...issueQuery(key), staleTime: Infinity })
              )
            )
          );
          promoted?.removeEventListener("abort", promoteSlice);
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
  // Its Retry is the reader's read, which joins a walk out and promotes it (`useReadRetry`).
  const ancestryRetry = useReadRetry(ancestry, ancestryKey);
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
    ancestryRetry,
    doneLoaded,
    epics,
    everyIssue,
    issues,
    listingError,
    missingParents,
    registry,
  };
}
