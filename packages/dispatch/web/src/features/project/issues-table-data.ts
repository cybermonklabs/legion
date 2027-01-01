import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef } from "react";
import { hasAnswer, type PageRead, readState, usePageReads } from "../../api/page-error";
import { issueListingQuery, issueQuery, listingFirstPageQuery } from "../../api/queries";
import { sameRead } from "../../api/read-purpose";
import type { IssueSummary } from "../../api/types";
import { claimIsTakeable } from "../../components/list/holder";
import { useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { openIssueStatuses } from "./board-model";
import { claimHolders } from "./issue-filters";
import { buildItems, type EpicAncestor, isEpic } from "./issues-table-model";

const PARENT_READS_IN_FLIGHT = 8;

export type IssueListing = { readonly project: string } | AdvancesListing;

export type AdvancesListing = {
  readonly advances: string;
  readonly own?: boolean;
  readonly statuses?: readonly string[];
  readonly moved?: boolean;
};

export function answeredWhole(listing: IssueListing): boolean {
  return (
    "advances" in listing &&
    listing.statuses !== undefined &&
    listing.statuses.every((status) => (openIssueStatuses as readonly string[]).includes(status))
  );
}

export function listsQueued(listing: IssueListing): boolean {
  return (
    !("advances" in listing) || listing.statuses === undefined || listing.statuses.includes("todo")
  );
}

export function readsInPages(listing: IssueListing): listing is AdvancesListing {
  return "advances" in listing && (listing.statuses === undefined || listing.advances === "none");
}

export type ListingRead = PageRead & {
  readonly data: readonly IssueSummary[] | undefined;
  readonly allIn: boolean;
  readonly total: number | undefined;
};

export function useListingRead(listing: IssueListing, open: boolean, enabled = true): ListingRead {
  const query = issueListingQuery(listing, open);
  const whole = useQuery({ ...query, enabled });
  const firstPage = listingFirstPageQuery(listing, open);
  const first = useInfiniteQuery({
    ...firstPage,
    enabled: enabled && readsInPages(listing) && whole.data === undefined,
  });
  const page = first.data?.pages[0];
  const complete = page !== undefined && (page.issues ?? []).length >= page.total;
  const rows = whole.data ?? page?.issues ?? undefined;
  const allIn = whole.data !== undefined || complete;
  const total = whole.data?.length ?? page?.total;
  const { error: ended, fetchStatus, refetch } = whole;
  const [wholeRead, firstRead] = usePageReads(
    [query.queryKey, firstPage.queryKey],
    [{ data: rows, error: ended, fetchStatus, refetch }, first]
  ) as [PageRead, PageRead];
  const firstRefused = whole.data === undefined && firstRead.kind === "refused";
  const { error, kind, replaced, stateNow } = firstRefused ? firstRead : wholeRead;
  const { hash } = wholeRead;
  const latest = useRef(stateNow);
  latest.current = stateNow;
  return useMemo(
    () =>
      ({
        allIn,
        data: rows,
        ended: { error: ended },
        error,
        fetchStatus,
        hash,
        kind,
        refetch,
        replaced,
        stateNow: () => latest.current(),
        total,
      }) as ListingRead,
    [allIn, rows, ended, error, fetchStatus, hash, kind, refetch, replaced, total]
  );
}

export const listingName = (listing: IssueListing): string =>
  "project" in listing
    ? listing.project
    : [
        `advances:${listing.advances}`,
        ...(listing.own ? ["own"] : []),
        ...(listing.statuses ?? []),
      ].join(":");

export function useIssueTableItems(
  listing: IssueListing,
  {
    openRead,
    readsRegistry,
    wantsDone,
  }: { openRead: ListingRead | undefined; readsRegistry: boolean; wantsDone: boolean }
) {
  const queryClient = useQueryClient();
  const everyIssue = useListingRead(listing, false, wantsDone);
  const doneLoaded = wantsDone && everyIssue.data !== undefined;
  const openIssues = useListingRead(listing, true, openRead === undefined && !doneLoaded);
  const issues = doneLoaded ? everyIssue : (openRead ?? openIssues);
  const listingError =
    wantsDone && everyIssue.error !== undefined
      ? everyIssue
      : issues.error !== undefined
        ? issues
        : undefined;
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
  const ancestry = useQuery({
    queryKey: ["issue-ancestors", listingName(listing), ...missingParents],
    enabled: missingParents.length > 0 && issues.allIn,
    retry: false,
    queryFn: async () => {
      const same = sameRead();
      const known = new Map<string, EpicAncestor>(all.map((issue) => [issue.key, issue]));
      const ancestors: EpicAncestor[] = [];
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
            slice.map((key) =>
              same(() => queryClient.fetchQuery({ ...issueQuery(key), staleTime: Infinity }))
            )
          );
          slice.forEach((key, index) => {
            const { queryKey } = issueQuery(key);
            const answer = answers[index];
            const ancestor =
              answer?.status === "fulfilled"
                ? answer.value
                : hasAnswer(readState(queryClient, queryKey))
                  ? queryClient.getQueryData(queryKey)
                  : undefined;
            if (ancestor === undefined) unreadable.add(key);
            else {
              known.set(ancestor.key, ancestor);
              ancestors.push(ancestor);
            }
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
        (issue) =>
          issue.claim === null ||
          claimIsTakeable(issue.claim, registry, undefined, issue.claim_liveness)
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
    registry,
  };
}
