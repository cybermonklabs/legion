/** The Content-Security-Policy reports `e2e/csp.e2e.ts` accepts, one entry each: the content of
 *  Dispatch's own pages that the report-only policy refuses and that the enforced policy of
 *  dispatch://INFRA-7181 must therefore allow, or that the change which finds it fixes first.
 *
 *  A report the rows meet is an entry here, never a filter: a row fails on any report no entry
 *  covers, and the run fails on an entry that matched nothing on a route a worker visited, so a
 *  stale entry cannot hide a regression. An entry names the directive and the blocked origin as
 *  the row reduces them (`blockedOrigin` in `e2e/csp.e2e.ts`), as Dispatch's report route logs
 *  them, so an entry reads the same as the report line production logs. */
export interface KnownReport {
  /** The entry of `e2e/review-routes.ts` this covers, by its `name`. */
  readonly route: string;
  /** The directive the browser reports, its `effectiveDirective`, for example `img-src`. */
  readonly directive: string;
  /** The origin of what was blocked, or the keyword a browser writes in its place (`inline`,
   *  `eval`, `data`). */
  readonly blocked: string;
  /** Why this content is Dispatch's own, and what the enforced policy needs for it. */
  readonly reason: string;
}

export const knownReports: readonly KnownReport[] = [];
