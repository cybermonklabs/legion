import type { IssueSummary } from "@legion/contracts";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { issueListingQuery, listingFirstPageQuery } from "../../api/queries";
import { claimIsTakeable } from "../../components/list/holder";
import { openIssueStatuses } from "../../lib/issue-status";
import { actorLabelText, useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { claimHolders } from "./issue-filters";
import { useIssueListClaimRoster } from "./issue-list-claim-roster";
import { buildItems, createdBy } from "./issues-table-model";

const agentsOf = (issues: readonly IssueSummary[]): readonly string[] => [
  ...issues.flatMap((issue) => {
    const creator = createdBy(issue);
    return creator?.kind === "session" ? [creator.id] : [];
  }),
  ...claimHolders(issues),
];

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

export interface ListingRead {
  readonly data: readonly IssueSummary[] | undefined;
  readonly allIn: boolean;
  readonly total: number | undefined;
  readonly firstPageRows?: number;
  readonly queueRows?: number;
  readonly isPending: boolean;
  readonly isError: boolean;
  readonly error: Error | null;
  readonly retrying: boolean;
  readonly refetch: () => Promise<unknown>;
}

const holdsData = (query: { state: { data: unknown } }) => query.state.data !== undefined;

export function useListingRead(
  listing: IssueListing,
  open: boolean,
  enabled = true,
  {
    partsAfter,
    readsFirst = true,
    readsWhole = true,
  }: { partsAfter?: Promise<void>; readsFirst?: boolean; readsWhole?: boolean } = {}
): ListingRead {
  const whole = useQuery({
    ...issueListingQuery(listing, open, partsAfter),
    enabled: enabled && (readsWhole || holdsData),
  });
  const first = useInfiniteQuery({
    ...listingFirstPageQuery(listing, open),
    enabled: enabled && readsFirst && whole.data === undefined,
  });
  const page = first.data?.pages[0];
  const complete = page?.next === null;
  const rows = whole.data ?? page?.items ?? undefined;
  const allIn = whole.data !== undefined || complete;
  const total = whole.data?.length ?? page?.total ?? undefined;
  const firstPageRows = page?.firstPageRows;
  const queueRows = listsQueued(listing) ? page?.queueRows : firstPageRows;
  const { error, isError, refetch } = whole;
  const retrying = isError && whole.isFetching;
  return useMemo(
    () => ({
      data: rows,
      allIn,
      total,
      firstPageRows,
      queueRows,
      isPending: rows === undefined && !isError,
      isError,
      error,
      retrying,
      refetch: () => refetch(),
    }),
    [rows, allIn, total, firstPageRows, queueRows, isError, error, retrying, refetch]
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
    readsNames,
    wantsDone,
  }: {
    openRead: ListingRead | undefined;
    readsNames: boolean;
    wantsDone: boolean;
  }
) {
  const everyIssue = useListingRead(listing, false, wantsDone, { readsFirst: false });
  const doneLoaded = wantsDone && everyIssue.allIn;
  const openIssues = useListingRead(listing, true, openRead === undefined && !doneLoaded, {
    readsWhole: !wantsDone || everyIssue.isError,
  });
  const issues = doneLoaded ? everyIssue : (openRead ?? openIssues);
  const listingError =
    wantsDone && everyIssue.isError ? everyIssue : issues.isError ? issues : undefined;
  const all = useMemo(() => issues.data ?? [], [issues.data]);
  const text = useAgentText(all, readsNames);
  const label = readsNames ? text.label : actorLabelText;
  const agents = useMemo(() => (readsNames ? agentsOf(all) : []), [all, readsNames]);
  const names = useAgentRegistry({ sessions: agents }, readsNames);
  const holders = useMemo(() => claimHolders(all), [all]);
  const registry = useAgentRegistry({ sessions: holders });
  useIssueListClaimRoster(issueListingQuery(listing).queryKey, all, registry);
  const allItems = useMemo(
    () =>
      buildItems(
        all,
        label,
        (issue) =>
          issue.claim === null ||
          claimIsTakeable(issue.claim, registry, undefined, issue.claim_liveness)
      ),
    [all, label, registry]
  );
  return {
    allItems,
    awaitsNames: !names.known && !names.isError,
    doneLoaded,
    everyIssue,
    issues,
    listingError,
    registry,
  };
}
