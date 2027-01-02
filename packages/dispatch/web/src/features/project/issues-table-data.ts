import type { IssueSummary } from "@legion/contracts";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useMemo, useRef } from "react";
import { type PageRead, usePageReads } from "../../api/page-error";
import { issueListingQuery, listingFirstPageQuery } from "../../api/queries";
import { claimIsTakeable } from "../../components/list/holder";
import { openIssueStatuses } from "../../lib/issue-status";
import { actorLabelText, useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { claimHolders } from "./issue-filters";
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
    readsNames,
    readsRegistry,
    wantsDone,
  }: {
    openRead: ListingRead | undefined;
    readsNames: boolean;
    readsRegistry: boolean;
    wantsDone: boolean;
  }
) {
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
  const text = useAgentText(all, readsNames);
  const label = readsNames ? text.label : actorLabelText;
  const agents = useMemo(() => (readsNames ? agentsOf(all) : []), [all, readsNames]);
  const names = useAgentRegistry({ sessions: agents }, readsNames);
  const holders = useMemo(() => (readsRegistry ? claimHolders(all) : []), [all, readsRegistry]);
  const registry = useAgentRegistry({ sessions: holders }, readsRegistry);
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
