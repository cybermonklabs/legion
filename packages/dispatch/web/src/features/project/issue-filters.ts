import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { useCallback } from "react";

import type { IssueSummary } from "../../api/types";
import type { FilterChip } from "../../components/filter-chips";
import {
  cappedTextParam,
  flagParam,
  repeatedParam,
  useAddressFields,
} from "../../lib/page-address";

export interface IssueFiltersState {
  readonly labels: readonly string[];
  readonly search: string;
  readonly needsYou: boolean;
  readonly unread: boolean;
  readonly unclaimed: boolean;
  readonly roots: boolean;
  readonly activeFilterCount: number;
  readonly activeFilters: FilterChip[];
  readonly setLabels: (next: string[]) => void;
  readonly setSearch: (next: string) => void;
  readonly setNeedsYou: (next: boolean) => void;
  readonly setUnclaimed: (next: boolean) => void;
  readonly setUnread: (next: boolean) => void;
  readonly setRoots: (next: boolean) => void;
}

export function claimHolders(issues: readonly IssueSummary[]): readonly string[] {
  return issues.flatMap((issue) =>
    issue.claim?.actor.kind === "session" ? [issue.claim.actor.id] : []
  );
}

const ISSUE_FILTER_PARAMS = {
  label: repeatedParam(),
  "needs-you": flagParam(),
  q: cappedTextParam(),
  unclaimed: flagParam(),
  unread: flagParam(),
  roots: flagParam(),
};

export function useIssueFilters(): IssueFiltersState {
  const [params, setParams] = useAddressFields(ISSUE_FILTER_PARAMS);
  const labels = params.label;
  const search = params.q;
  const needsYou = params["needs-you"];
  const unread = params.unread;
  const unclaimed = params.unclaimed;
  const roots = params.roots;
  const setSearch = useCallback((next: string) => setParams({ q: next }), [setParams]);
  const setLabels = useCallback((next: string[]) => setParams({ label: next }), [setParams]);
  const setNeedsYou = useCallback((next: boolean) => setParams({ "needs-you": next }), [setParams]);
  const setUnread = useCallback((next: boolean) => setParams({ unread: next }), [setParams]);
  const setUnclaimed = useCallback((next: boolean) => setParams({ unclaimed: next }), [setParams]);
  const setRoots = useCallback((next: boolean) => setParams({ roots: next }), [setParams]);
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
    ...(needsYou ? [{ label: DISPATCH_NAMES.open_asks, remove: () => setNeedsYou(false) }] : []),
    ...(unread ? [{ label: "Unread", remove: () => setUnread(false) }] : []),
    ...(unclaimed ? [{ label: "Unclaimed", remove: () => setUnclaimed(false) }] : []),
    ...(roots ? [{ label: "Roots only", remove: () => setRoots(false) }] : []),
  ];
  return {
    activeFilterCount,
    activeFilters,
    labels,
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
    unread,
  };
}
