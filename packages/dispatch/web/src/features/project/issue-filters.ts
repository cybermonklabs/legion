import { useQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { projectIssuesQuery } from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import type { FilterChip } from "../../components/filter-chips";
import {
  cappedTextParam,
  flagParam,
  repeatedParam,
  useAddressFields,
} from "../../lib/page-address";
import { claimIsTakeable } from "../issue/claim-state";
import { useAgentRegistry } from "../refs/agent-registry";
import { issueIsUnread } from "./issue-unread";

export interface IssueFiltersState {
  /** The project's `?label=` values (every one required, case-insensitively). */
  readonly labels: readonly string[];
  readonly search: string;
  readonly needsYou: boolean;
  readonly unread: boolean;
  /** Only issues an agent could pick up: nobody has claimed them, or the server would hand the
   *  claim to the next agent that asks (`claimIsTakeable`) - its holder has gone, or has missed
   *  its heartbeats for longer than the claim's grace. A holder that has missed its heartbeats
   *  inside that grace keeps the issue, and the server refuses the take, so it stays out of
   *  this list (dispatch://INFRA-392). */
  readonly unclaimed: boolean;
  /** Why the Unclaimed filter cannot tell which claims are takeable while it is on: the agent
   *  list is `refilling`, or its read failed (`unreachable`). Until it can, every session's
   *  claim counts as held - no claim is called free from a list that did not answer - and the
   *  control row says so. `undefined` while the filter is off or the list is current or loading. */
  readonly unclaimedUnchecked: "refilling" | "unreachable" | undefined;
  readonly activeFilterCount: number;
  /** The Board's chips, one per narrowing that is on, as `filterChips` draws them. */
  readonly activeFilters: FilterChip[];
  readonly setLabels: (next: string[]) => void;
  readonly setSearch: (next: string) => void;
  readonly setNeedsYou: (next: boolean) => void;
  readonly setUnclaimed: (next: boolean) => void;
  readonly setUnread: (next: boolean) => void;
  /** Whether `issue` passes every active filter. */
  readonly matches: (issue: IssueSummary, lastReadSequence: number) => boolean;
}

/** The sessions holding a claim among `issues`: the ones the Unclaimed filter and the Claimed by
 *  filter's free facet judge before a row is drawn, so the registry read names every one. */
export function claimHolders(issues: readonly IssueSummary[]): readonly string[] {
  return issues.flatMap((issue) =>
    issue.claim?.actor.kind === "session" ? [issue.claim.actor.id] : []
  );
}

const NO_ISSUES: readonly IssueSummary[] = [];

/** The project page's own parameters, under the names they have always had. A module-level
 *  constant: `useAddressFields` memoizes what it reads on this object's identity, so a spec
 *  built in a render would hand every render new arrays. */
const ISSUE_FILTER_PARAMS = {
  label: repeatedParam(),
  "needs-you": flagParam(),
  q: cappedTextParam(),
  unclaimed: flagParam(),
  unread: flagParam(),
};

/**
 * The project page's issue filters, read from and written to the URL - `?label=` (repeatable),
 * `?q=`, `?needs-you=1`, `?unread=1`, `?unclaimed=1` - so the control row and the issues table share
 * one filter state and a filtered view survives a reload. Every write replaces the history
 * entry, as the label filter always has. The table's own `?status=` column filter is its
 * business, not this hook's. `listed` is the issues `matches` judges: while the Unclaimed filter
 * is on, the registry read names every one's claim holder, drawn or not.
 */
export function useIssueFilters(listed: readonly IssueSummary[] = NO_ISSUES): IssueFiltersState {
  const [params, setParams] = useAddressFields(ISSUE_FILTER_PARAMS);
  const labels = params.label;
  const search = params.q;
  const needsYou = params["needs-you"];
  const unread = params.unread;
  const unclaimed = params.unclaimed;
  const holders = useMemo(() => (unclaimed ? claimHolders(listed) : []), [listed, unclaimed]);
  const registry = useAgentRegistry({ sessions: holders }, unclaimed);
  const setSearch = useCallback((next: string) => setParams({ q: next }), [setParams]);
  const setLabels = useCallback((next: string[]) => setParams({ label: next }), [setParams]);
  const setNeedsYou = useCallback((next: boolean) => setParams({ "needs-you": next }), [setParams]);
  const setUnread = useCallback((next: boolean) => setParams({ unread: next }), [setParams]);
  const setUnclaimed = useCallback((next: boolean) => setParams({ unclaimed: next }), [setParams]);
  const matches = useCallback(
    (issue: IssueSummary, lastReadSequence: number): boolean => {
      const query = search.trim().toLocaleLowerCase();
      return (
        (!needsYou || issue.open_asks > 0) &&
        (!unread || issueIsUnread(issue, lastReadSequence)) &&
        (!unclaimed || issue.claim === null || claimIsTakeable(issue.claim, registry)) &&
        (query === "" ||
          issue.key.toLocaleLowerCase().includes(query) ||
          issue.title.toLocaleLowerCase().includes(query))
      );
    },
    [needsYou, registry, search, unclaimed, unread]
  );
  const activeFilterCount =
    labels.length +
    Number(search.trim() !== "") +
    Number(needsYou) +
    Number(unread) +
    Number(unclaimed);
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
  ];
  return {
    activeFilterCount,
    activeFilters,
    labels,
    matches,
    needsYou,
    search,
    setLabels,
    setNeedsYou,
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

/**
 * The issues the project's Board draws, read by the one selection the mounted board
 * (`IssueBoard.tsx`) and the reads the shell starts before its chunk arrives
 * (`ProjectPageReads.tsx`'s `BoardReads`) both make: every issue of the project, whatever the
 * labels pick (`all`), which the filters read, since the issues the Unclaimed filter judges are
 * among them; and, while `?label=` is active, the server-filtered list under the same
 * query-key pair the List keeps, which is the list the Board draws (`issues`).
 */
export function useBoardIssues(project: string) {
  const all = useQuery(projectIssuesQuery(project, []));
  const filters = useIssueFilters(all.data);
  const labelled = useQuery({
    ...projectIssuesQuery(project, filters.labels),
    enabled: filters.labels.length > 0,
  });
  return { all, filters, issues: filters.labels.length === 0 ? all : labelled };
}
