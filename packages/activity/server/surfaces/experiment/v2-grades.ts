import type { z } from "zod";
import type { experimentItemSchema } from "../../../shared/experiment-api";
import type { Experiment } from "./contract";

type Grades = z.input<typeof experimentItemSchema>["grades"];
type Graded = Experiment["graded"];
type GradeRun = NonNullable<NonNullable<Graded["measures"]>[number]["before"]>;

// The reader keeps the store's integer IDs as text; the grade row parse admits only positive safe
// integers there, so each one converts back exactly.
function itemRun(run: GradeRun) {
  return {
    repository_id: run.repositoryId === null ? null : Number(run.repositoryId),
    repo: run.repo,
    branch: run.branch,
    commit: run.commit,
    release_slug: run.releaseSlug,
    release_commit: run.releaseCommit,
    run_id: run.runId === null ? null : Number(run.runId),
    run_attempt: run.runAttempt,
    pushed_at: run.pushedAt,
    graded_at: run.gradedAt,
    loaded_at: run.loadedAt,
    state: run.state,
    reason: run.reason,
    decision_url: run.decisionUrl,
    build_functions: run.functions,
    build_proofs: run.proofs,
    build_links: run.links,
    points: run.points,
    totals: run.totals,
  };
}

/**
 * The item's `grades` from the scoped grade read. With no measure read, the read's own reason
 * explains why. Otherwise each measure carries its own reason, and `reason` is the read-wide one: a
 * failed refresh that left an earlier read in place, a listing with no publication time, or an
 * unchecked replica.
 */
export function itemGrades(graded: Graded, source: Experiment["sources"]["grades"]): Grades {
  if (graded.measures === undefined) return { measures: [], reason: graded.reason };
  return {
    measures: graded.measures.map(({ measure, coverage, before, runs, added, reason }) => ({
      measure,
      coverage: coverage.map((row) => ({
        covered_from: row.coveredFrom,
        covered_until: row.coveredUntil,
        listed_at: row.listedAt,
        state: row.state,
        reason: row.reason,
      })),
      before: before && itemRun(before),
      runs: runs === null ? null : runs.map(itemRun),
      added: added && {
        build_functions: added.functions,
        points: added.points,
        from: added.from,
        through: added.through,
        covers_window: added.coversWindow,
      },
      reason,
    })),
    reason: source.refreshReason ?? null,
  };
}
