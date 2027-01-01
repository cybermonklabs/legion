import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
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

export interface ListingRead {
  readonly data: readonly IssueSummary[] | undefined;
  readonly allIn: boolean;
  readonly total: number | undefined;
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly refetch: () => Promise<unknown>;
}

export function useListingRead(listing: IssueListing, open: boolean, enabled = true): ListingRead {
  const whole = useQuery({ ...issueListingQuery(listing, open), enabled });
  const first = useInfiniteQuery({
    ...listingFirstPageQuery(listing, open),
    enabled: enabled && readsInPages(listing) && whole.data === undefined,
  });
  const page = first.data?.pages[0];
  const complete = page !== undefined && (page.issues ?? []).length >= page.total;
  const rows = whole.data ?? page?.issues ?? undefined;
  const allIn = whole.data !== undefined || complete;
  const total = whole.data?.length ?? page?.total;
  const { isError, refetch } = whole;
  return useMemo(
    () => ({
      data: rows,
      allIn,
      total,
      isPending: rows === undefined && !isError,
      isError,
      refetch: () => refetch(),
    }),
    [rows, allIn, total, isError, refetch]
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

export interface DoneRead {
  readonly issues: ListingRead;
  readonly readsEpics: boolean;
}

export function useIssueTableItems(
  listing: IssueListing,
  {
    done,
    openRead,
    readsRegistry,
    wantsDone,
  }: {
    done?: DoneRead | undefined;
    openRead: ListingRead | undefined;
    readsRegistry: boolean;
    wantsDone: boolean;
  }
) {
  const queryClient = useQueryClient();
  const ofDone = done !== undefined;
  const everyIssue = useListingRead(listing, false, wantsDone);
  const doneLoaded = wantsDone && everyIssue.data !== undefined;
  const openIssues = useListingRead(
    listing,
    true,
    done === undefined ? openRead === undefined && !doneLoaded : done.readsEpics
  );
  const issues = done?.issues ?? (doneLoaded ? everyIssue : (openRead ?? openIssues));
  const listingError =
    wantsDone && everyIssue.isError ? everyIssue : issues.isError ? issues : undefined;
  const all = useMemo(() => issues.data ?? [], [issues.data]);
  const text = useAgentText(all);
  const holders = useMemo(() => (readsRegistry ? claimHolders(all) : []), [all, readsRegistry]);
  const registry = useAgentRegistry({ sessions: holders }, readsRegistry);
  const beside = done?.readsEpics === true ? openIssues.data : undefined;
  const family = useMemo(() => (beside === undefined ? all : [...beside, ...all]), [all, beside]);
  const walksParents = done === undefined ? issues.allIn : done.readsEpics && openIssues.allIn;
  const missingParents = useMemo(() => {
    if (ofDone && !walksParents) return [];
    const keys = new Set(family.map((issue) => issue.key));
    return [
      ...new Set(
        family.flatMap((issue) => (issue.parent && !keys.has(issue.parent) ? [issue.parent] : []))
      ),
    ];
  }, [family, ofDone, walksParents]);
  const ancestry = useQuery({
    queryKey: ["issue-ancestors", listingName(listing), ...missingParents],
    enabled: missingParents.length > 0 && walksParents,
    retry: false,
    queryFn: async () => {
      const same = sameRead();
      const known = new Map<string, EpicAncestor>(family.map((issue) => [issue.key, issue]));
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
        [...(beside ?? []), ...(ancestry.data?.ancestors ?? [])],
        (issue) =>
          issue.claim === null ||
          claimIsTakeable(issue.claim, registry, undefined, issue.claim_liveness)
      ),
    [all, text, beside, ancestry.data, registry]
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
    registry,
  };
}
