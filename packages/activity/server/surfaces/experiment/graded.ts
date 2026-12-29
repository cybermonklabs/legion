import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model";
import { type Bindings, iso } from "../../selection";
import type { Experiment } from "./contract";
import { gradesSurface } from "./grades";

type Graded = Experiment["graded"];
type Grade = NonNullable<Graded["repositories"][number]["before"]>;

interface Row {
  repo: string;
  commit: string;
  pushedAt: number;
  gradedAt: number;
  functions: number | null;
  proofs: number | null;
  links: number | null;
  points: number | null;
}

function gradeOf(row: Row): Grade {
  return {
    commit: row.commit,
    pushedAt: iso(row.pushedAt),
    gradedAt: iso(row.gradedAt),
    functions: row.functions,
    proofs: row.proofs,
    links: row.links,
    points: row.points,
  };
}

const unknownOf = (reason: string): Graded => ({
  repositories: [],
  functionsAdded: null,
  pointsAdded: null,
  coversWindow: false,
  reason,
});

const difference = (newest: number | null, start: number | null) =>
  newest === null || start === null ? null : newest - start;

/**
 * The grades of each repository experiment over the window [from, to), by push time: the last
 * grade pushed before it, each grade pushed in it, and the change from the last grade before the
 * window (or else the first in it) to the newest in it.
 */
export function readGraded(
  db: Database,
  repositories: readonly string[],
  from: number,
  to: number,
  replicaStatusUnavailable = false
): Graded {
  if (repositories.length === 0)
    return unknownOf("the experiment has no repository of its own, so no grade of it is known");
  const preparation = surfacePreparation(db, gradesSurface);
  if (preparation?.generation == null)
    return unknownOf(
      preparation?.reason
        ? `the grades were not read: ${preparation.reason}`
        : "the grades have not been read yet"
    );
  const rows = db
    .query<Row, Bindings>(
      `SELECT repo, commit_sha AS "commit", pushed_at AS pushedAt, graded_at AS gradedAt,
         functions, proofs, links, points
       FROM experiment_grades
       WHERE substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($repositories))
         AND pushed_at < $to
       ORDER BY repo, pushed_at, ci_run`
    )
    .all({ repositories: JSON.stringify(repositories), to });
  const byRepo = new Map<string, Row[]>();
  for (const row of rows) byRepo.set(row.repo, [...(byRepo.get(row.repo) ?? []), row]);
  const found = [...byRepo.keys()].map((repo) => repo.slice(repo.indexOf("/") + 1));
  const missing = repositories.filter((name) => !found.includes(name));
  let functionsAdded: number | null = missing.length > 0 ? null : 0;
  let pointsAdded: number | null = missing.length > 0 ? null : 0;
  let coversWindow = missing.length === 0;
  const listed = [...byRepo].map(([repo, kept]) => {
    const before = kept.filter((row) => row.pushedAt < from).at(-1) ?? null;
    const grades = kept.filter((row) => row.pushedAt >= from);
    const start = before ?? grades[0] ?? null;
    const newest = grades.at(-1) ?? null;
    const added =
      start !== null && newest !== null
        ? {
            functions: difference(newest.functions, start.functions),
            points: difference(newest.points, start.points),
            from: iso(start.pushedAt),
            through: iso(newest.pushedAt),
            coversWindow: before !== null,
          }
        : null;
    functionsAdded =
      functionsAdded === null || added?.functions == null ? null : functionsAdded + added.functions;
    pointsAdded = pointsAdded === null || added?.points == null ? null : pointsAdded + added.points;
    coversWindow = coversWindow && added?.coversWindow === true;
    return {
      repo,
      before: before === null ? null : gradeOf(before),
      grades: grades.map(gradeOf),
      added,
    };
  });
  const replicaReason = "replica status is unavailable for events.graded_runs";
  const reason =
    missing.length > 0
      ? replicaStatusUnavailable
        ? `the grade read returned no records for ${missing.join(", ")}. Replica status is unavailable for events.graded_runs`
        : `the telemetry pipeline holds no grade of ${missing.join(", ")}: its grade loader does not read these runs yet (LINUX-4116)`
      : listed.some((repository) => repository.added === null)
        ? replicaStatusUnavailable
          ? replicaReason
          : "no grade was pushed in the window"
        : null;
  return {
    repositories: listed,
    functionsAdded,
    pointsAdded,
    coversWindow,
    reason,
  };
}
