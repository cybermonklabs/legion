import { useCallback, useMemo } from "react";

import type { IssueSummary } from "../../api/types";
import type { FilterChip } from "../../components/filter-chips";
import {
  cappedTextParam,
  flagParam,
  repeatedParam,
  useAddressFields,
} from "../../lib/page-address";
import { claimIsTakeable } from "../issue/ClaimChip";
import { useAgentRegistry } from "../refs/agent-registry";
import { issueIsUnread } from "./UnreadDot";

export interface IssueFiltersState {
  readonly labels: readonly string[];
  readonly search: string;
  readonly needsYou: boolean;
  readonly unread: boolean;
  readonly unclaimed: boolean;
  readonly unclaimedUnchecked: "refilling" | "unreachable" | undefined;
  readonly roots: boolean;
  readonly activeFilterCount: number;
  readonly activeFilters: FilterChip[];
  readonly setLabels: (next: string[]) => void;
  readonly setSearch: (next: string) => void;
  readonly setNeedsYou: (next: boolean) => void;
  readonly setUnclaimed: (next: boolean) => void;
  readonly setUnread: (next: boolean) => void;
  readonly setRoots: (next: boolean) => void;
  readonly matches: (issue: IssueSummary, lastReadSequence: number) => boolean;
}

export function claimHolders(issues: readonly IssueSummary[]): readonly string[] {
  return issues.flatMap((issue) =>
    issue.claim?.actor.kind === "session" ? [issue.claim.actor.id] : []
  );
}

const NO_ISSUES: readonly IssueSummary[] = [];

const ISSUE_FILTER_PARAMS = {
  label: repeatedParam(),
  "needs-you": flagParam(),
  q: cappedTextParam(),
  unclaimed: flagParam(),
  unread: flagParam(),
  roots: flagParam(),
};

export function useIssueFilters(listed: readonly IssueSummary[] = NO_ISSUES): IssueFiltersState {
  const [params, setParams] = useAddressFields(ISSUE_FILTER_PARAMS);
  const labels = params.label;
  const search = params.q;
  const needsYou = params["needs-you"];
  const unread = params.unread;
  const unclaimed = params.unclaimed;
  const roots = params.roots;
  const holders = useMemo(() => (unclaimed ? claimHolders(listed) : []), [listed, unclaimed]);
  const registry = useAgentRegistry({ sessions: holders }, unclaimed);
  const setSearch = useCallback((next: string) => setParams({ q: next }), [setParams]);
  const setLabels = useCallback((next: string[]) => setParams({ label: next }), [setParams]);
  const setNeedsYou = useCallback((next: boolean) => setParams({ "needs-you": next }), [setParams]);
  const setUnread = useCallback((next: boolean) => setParams({ unread: next }), [setParams]);
  const setUnclaimed = useCallback((next: boolean) => setParams({ unclaimed: next }), [setParams]);
  const setRoots = useCallback((next: boolean) => setParams({ roots: next }), [setParams]);
  const matches = useCallback(
    (issue: IssueSummary, lastReadSequence: number): boolean => {
      const query = search.trim().toLocaleLowerCase();
      return (
        (!needsYou || issue.open_asks > 0) &&
        (!unread || issueIsUnread(issue, lastReadSequence)) &&
        (!unclaimed ||
          issue.claim === null ||
          claimIsTakeable(issue.claim, registry, undefined, issue.claim_liveness)) &&
        (!roots || issue.parent === null) &&
        (query === "" ||
          issue.key.toLocaleLowerCase().includes(query) ||
          issue.title.toLocaleLowerCase().includes(query))
      );
    },
    [needsYou, registry, roots, search, unclaimed, unread]
  );
  const activeFilterCount =
    labels.length +
    Number(search.trim() !== "") +
    Number(needsYou) +
    Number(unread) +
    Number(unclaimed) +
    Number(roots);
  const activeFilters: FilterChip[] = [
    ...labels.map((label) => ({
      label: `Label: ${label}`,
      remove: () => setLabels(labels.filter((current) => current !== label)),
    })),
    ...(search.trim() === ""
      ? []
      : [{ label: `Search: ${search.trim()}`, remove: () => setSearch("") }]),
    ...(needsYou ? [{ label: "Needs you", remove: () => setNeedsYou(false) }] : []),
    ...(unread ? [{ label: "Unread", remove: () => setUnread(false) }] : []),
    ...(unclaimed ? [{ label: "Unclaimed", remove: () => setUnclaimed(false) }] : []),
    ...(roots ? [{ label: "Roots only", remove: () => setRoots(false) }] : []),
  ];
  return {
    activeFilterCount,
    activeFilters,
    labels,
    matches,
    needsYou,
    roots,
    search,
    setLabels,
    setNeedsYou,
    setRoots,
    setSearch,
    setUnclaimed,
    setUnread,
    unclaimed,
    unclaimedUnchecked:
      unclaimed && registry.isError
        ? registry.refilling
          ? "refilling"
          : "unreachable"
        : undefined,
    unread,
  };
}
