import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model";
import { type Bindings, iso, keptRead } from "../../selection";
import type { Experiment } from "./contract";
import { gradesSurface } from "./grades";
import { experimentRepositories } from "./merges";

type Graded = Experiment["graded"];
type Grade = NonNullable<Graded["repositories"][number]["before"]>;

interface Row {
  repo: string;
  commit: string;
  pushedAt: number;
  gradedAt: number;
  registered: number;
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
 * window (or else the first in it) to the newest in it. A grade whose run the grade registry
 * does not admit shows no count, and leaves unknown each change and total it would be in. The
 * totals are unknown while an experiment of the scope names no repository or the registry names
 * no grade of a repository.
 */
export function readGraded(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number
): Graded {
  const preparation = surfacePreparation(db, gradesSurface);
  if (keptRead(preparation) === null)
    return unknownOf(
      preparation?.reason
        ? `the grades were not read: ${preparation.reason}`
        : "the grades have not been read yet"
    );
  const { repositories, unnamed } = experimentRepositories(experiments);
  const rows = db
    .query<Row, Bindings>(
      `SELECT repo, commit_sha AS "commit", pushed_at AS pushedAt, graded_at AS gradedAt, registered,
         CASE WHEN registered = 1 THEN functions END AS functions,
         CASE WHEN registered = 1 THEN proofs END AS proofs,
         CASE WHEN registered = 1 THEN links END AS links,
         CASE WHEN registered = 1 THEN points END AS points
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
  const known = unnamed === null && missing.length === 0;
  let functionsAdded: number | null = known ? 0 : null;
  let pointsAdded: number | null = known ? 0 : null;
  let coversWindow = known;
  let unregistered = 0;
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
    for (const row of before === null ? grades : [before, ...grades])
      if (row.registered !== 1) unregistered += 1;
    return {
      repo,
      before: before === null ? null : gradeOf(before),
      grades: grades.map(gradeOf),
      added,
    };
  });
  const reasons = [
    unnamed,
    missing.length > 0 ? `the grade registry names no grade of ${missing.join(", ")} yet` : null,
    unregistered === 0
      ? null
      : unregistered === 1
        ? "the run of 1 grade is not registered or not signed, so the grade registry does not vouch for it"
        : `the runs of ${unregistered} grades are not registered or not signed, so the grade registry does not vouch for them`,
    missing.length === 0 && listed.some((repository) => repository.added === null)
      ? "no grade was pushed in the window"
      : null,
  ].filter((reason) => reason !== null);
  return {
    repositories: listed,
    functionsAdded,
    pointsAdded,
    coversWindow,
    reason: reasons.length === 0 ? null : reasons.join("; "),
  };
}
