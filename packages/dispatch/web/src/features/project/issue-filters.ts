import { useCallback } from "react";

import type { IssueSummary } from "../../api/types";
import { flagParam, repeatedParam, useAddressFields } from "../../lib/page-address";

export interface IssueFiltersState {
  /** The project's `?label=` values (every one required, case-insensitively). */
  readonly labels: readonly string[];
  readonly needsYou: boolean;
  readonly unread: boolean;
  /** Only issues an agent could pick up: nobody has claimed them, or the server would hand the
   *  claim to the next agent that asks (`claimIsTakeable`) - its holder has gone, or has missed
   *  its heartbeats for longer than the claim's grace. A holder that has missed its heartbeats
   *  inside that grace keeps the issue, and the server refuses the take, so it stays out of
   *  this list (dispatch://INFRA-392). */
  readonly unclaimed: boolean;
  readonly setLabels: (next: string[]) => void;
  readonly setNeedsYou: (next: boolean) => void;
  readonly setUnclaimed: (next: boolean) => void;
  readonly setUnread: (next: boolean) => void;
}

/** The sessions holding a claim among `issues`: the ones the Unclaimed filter and the Claimed by
 *  filter's free facet judge before a row is drawn, so the registry read names every one. */
export function claimHolders(issues: readonly IssueSummary[]): readonly string[] {
  return issues.flatMap((issue) =>
    issue.claim?.actor.kind === "session" ? [issue.claim.actor.id] : []
  );
}

/** The project page's own parameters, under the names they have always had. A module-level
 *  constant: `useAddressFields` memoizes what it reads on this object's identity, so a spec
 *  built in a render would hand every render new arrays. */
const ISSUE_FILTER_PARAMS = {
  label: repeatedParam(),
  "needs-you": flagParam(),
  unclaimed: flagParam(),
  unread: flagParam(),
};

/** The Needs you and Unread flags `params` sets, read as the page reads its own (`?needs-you=1`,
 *  `?unread=1`): for an address that is not the page's, as a view's own address. */
export function readIssueFlags(
  params: URLSearchParams
): Pick<IssueFiltersState, "needsYou" | "unread"> {
  return {
    needsYou: ISSUE_FILTER_PARAMS["needs-you"].read(params, "needs-you"),
    unread: ISSUE_FILTER_PARAMS.unread.read(params, "unread"),
  };
}

/**
 * The project page's issue filters, read from and written to the URL - `?label=` (repeatable),
 * `?needs-you=1`, `?unread=1`, `?unclaimed=1` - so a reload keeps the view. The table owns
 * `?q=` and `?status=`, and its row read names the claim holders before narrowing by Unclaimed.
 */
export function useIssueFilters(): IssueFiltersState {
  const [params, setParams] = useAddressFields(ISSUE_FILTER_PARAMS);
  const labels = params.label;
  const needsYou = params["needs-you"];
  const unread = params.unread;
  const unclaimed = params.unclaimed;
  const setLabels = useCallback((next: string[]) => setParams({ label: next }), [setParams]);
  const setNeedsYou = useCallback((next: boolean) => setParams({ "needs-you": next }), [setParams]);
  const setUnread = useCallback((next: boolean) => setParams({ unread: next }), [setParams]);
  const setUnclaimed = useCallback((next: boolean) => setParams({ unclaimed: next }), [setParams]);
  return {
    labels,
    needsYou,
    setLabels,
    setNeedsYou,
    setUnclaimed,
    setUnread,
    unclaimed,
    unread,
  };
}
