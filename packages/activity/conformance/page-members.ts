/*
 * The members of the page's own read that no member of the version 2 answer holds, each with the
 * reason. The driver fails on a page number that is in neither this list nor the member table, so
 * a number the tool shows and the API does not give is reported rather than lost (INFRA-2946 R6).
 *
 * `*` is one row of a list, `**` is everything under the member.
 */

export interface PageSkip {
  shape: string;
  reason: string;
}

export const pageSkips: readonly PageSkip[] = [
  {
    shape: "/receipt/**",
    reason:
      "the read's own receipt: the driver reads its scope, window and generation, and the answer carries the sources in `sources`; the answer has no coverage list, data cut or classifier version",
  },
  {
    shape: "/delivered/rule",
    reason: "the delivered-proof rule in words; the design's `delivered` has no such member",
  },
  {
    shape: "/delivered/repositories/*/repositoryId",
    reason: "the design's `delivered.repositories` is a list of names, kept for audit only",
  },
  {
    shape: "/delivered/repositories/*/runKey",
    reason: "the design's `delivered.repositories` is a list of names, kept for audit only",
  },
  {
    shape: "/delivered/pulls/*/repositoryId",
    reason: "the design's `pulls` item has repo, number, sha, merged_at, kind and changed_paths",
  },
  {
    shape: "/delivered/pulls/*/runKey",
    reason: "the design's `pulls` item has repo, number, sha, merged_at, kind and changed_paths",
  },
  {
    shape: "/delivered/commits/*/repositoryId",
    reason: "the design's `commits` item has repo, sha, committed_at, kind and changed_paths",
  },
  {
    shape: "/delivered/commits/*/runKey",
    reason: "the design's `commits` item has repo, sha, committed_at, kind and changed_paths",
  },
  {
    shape: "/delivered/commits/*/changedPathsReason",
    reason:
      "why the page needs a fresh read before it shows the files; the answer has no such member",
  },
  {
    shape: "/tools/hosts/*",
    reason: "the hosts whose calls the page's read misses; the answer gives the reason alone",
  },
  {
    shape: "/tools/from",
    reason: "the page's partial calls read; the answer gives the reason alone",
  },
  {
    shape: "/tools/through",
    reason: "the page's partial calls read; the answer gives the reason alone",
  },
  {
    shape: "/tools/classes/*/byRole/**",
    reason: "the page's tool time by class and role; the answer splits tool time by class alone",
  },
  {
    shape: "/total/workMeasuredThrough",
    reason: "the host cutoff that bounds the page's known work; the answer has no such member",
  },
  {
    shape: "/roles/*/workMeasuredThrough",
    reason: "the host cutoff that bounds the page's known work; the answer has no such member",
  },
  {
    shape: "/roles/*/top/*/workMeasuredThrough",
    reason: "the host cutoff that bounds the page's known work; the answer has no such member",
  },
  {
    shape: "/roles/*/top/*/title",
    reason:
      "neither server sends a session's title (API design, 'Members that only one server sends')",
  },
  {
    shape: "/roles/*/top/*/workMs",
    reason: "the page's own copy of the session's `parts.work`, which the driver compares",
  },
  {
    shape: "/graded/scoped",
    reason: "the page's mark for a scoped grade read; the answer has one row for each measure",
  },
  {
    shape: "/graded/repositories/**",
    reason: "the page's older grade summary by repository; the answer has one row for each measure",
  },
  {
    shape: "/graded/functionsAdded",
    reason: "the page's sum across repositories; the answer keeps each measure's own `added`",
  },
  {
    shape: "/graded/pointsAdded",
    reason: "the page's sum across repositories; the answer keeps each measure's own `added`",
  },
  {
    shape: "/graded/coversWindow",
    reason: "the page's sum across repositories; the answer keeps each measure's own `added`",
  },
  {
    shape: "/graded/measures/*/before/totals/**",
    reason:
      "the driver compares the totals of each listed run; `before` is compared member by member",
  },
  {
    shape: "/sources/*/failure/**",
    reason: "the page's description of a failed grade read; the answer's source carries the reason",
  },
  {
    shape: "/sources/grades/refreshReason",
    reason: "the page's own refresh failure; the answer's source carries the reason",
  },
];

/*
 * The page members the driver reads as the key that joins a page row to the answer's row, in
 * `pageRows`. They are read, not compared: a value that differs makes the row itself missing,
 * which the comparison reports as a row the answer does not hold.
 */
export const pageKeys: readonly string[] = [
  "/delivered/pulls/*/sha",
  "/delivered/commits/*/sha",
  "/delivered/days/*/day",
  "/delivered/pulls/*/changedPaths/*/path",
  "/delivered/commits/*/changedPaths/*/path",
  "/tools/classes/*/class",
  "/others/tools/*/class",
];
