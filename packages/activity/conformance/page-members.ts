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
    shape: "/mergedPulls/repositories/*/repositoryId",
    reason: "the design's `merged_pulls.repositories` is a list of names, kept for audit only",
  },
  {
    shape: "/mergedPulls/repositories/*/runKey",
    reason: "the design's `merged_pulls.repositories` is a list of names, kept for audit only",
  },
  {
    shape: "/mergedPulls/pulls/*/repositoryId",
    reason: "the design's `pulls` item has repo, number, sha and merged_at",
  },
  {
    shape: "/mergedPulls/pulls/*/runKey",
    reason: "the design's `pulls` item has repo, number, sha and merged_at",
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
    shape: "/graded/measures/*/before/totals/**",
    reason:
      "the driver compares the totals of each listed run; `before` is compared member by member",
  },
  {
    shape: "/record/runs/*/experiment",
    reason:
      "the MLflow experiment the page's run is kept under; the answer's record is the item's own experiment's, so it does not name it again",
  },
];

/*
 * The page members the driver reads as the key that joins a page row to the answer's row, in
 * `pageRows`. They are read, not compared: a value that differs makes the row itself missing,
 * which the comparison reports as a row the answer does not hold.
 */
export const pageKeys: readonly string[] = [
  "/mergedPulls/pulls/*/sha",
  "/mergedPulls/days/*/day",
  "/tools/classes/*/class",
  "/others/tools/*/class",
];
