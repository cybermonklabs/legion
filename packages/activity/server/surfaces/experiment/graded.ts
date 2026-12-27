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
  startedAt: number;
  finishedAt: number;
  pushedAt: number | null;
  gradedAt: number | null;
  functions: number | null;
  proofs: number | null;
  links: number | null;
  points: number | null;
  openPoints: number | null;
  unread: string | null;
}

function gradeOf(row: Row): Grade {
  return {
    commit: row.commit,
    startedAt: iso(row.startedAt),
    finishedAt: iso(row.finishedAt),
    pushedAt: row.pushedAt === null ? null : iso(row.pushedAt),
    gradedAt: row.gradedAt === null ? null : iso(row.gradedAt),
    functions: row.functions,
    proofs: row.proofs,
    links: row.links,
    points: row.points ?? 0,
    openPoints: row.openPoints,
  };
}

const unknownOf = (reason: string): Graded => ({
  repositories: [],
  functionsAdded: null,
  pointsAdded: null,
  coversWindow: false,
  reason,
});

/**
 * The grades of each repository experiment over the window [from, to): the last readable grade
 * that started before it, each grade that started in it, and the change from the last grade before
 * the window (or else the first in it) to the newest grade in it. A run with no readable result is
 * listed with its reason; it changes nothing, since a cancelled run only means a newer push replaced
 * it and the newest readable grade still names its commit and time.
 */
export function readGraded(
  db: Database,
  repositories: readonly string[],
  from: number,
  to: number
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
      `SELECT repo, commit_sha AS "commit", started_at AS startedAt, finished_at AS finishedAt,
         pushed_at AS pushedAt, graded_at AS gradedAt, functions, proofs, links, points,
         open_points AS openPoints, unread
       FROM experiment_grades
       WHERE substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($repositories))
         AND started_at < $to
       ORDER BY repo, started_at, run_id`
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
    const readable = kept.filter((row) => row.unread === null);
    const before = readable.filter((row) => row.startedAt < from).at(-1) ?? null;
    const grades = readable.filter((row) => row.startedAt >= from);
    const start = before ?? grades[0] ?? null;
    const newest = grades.at(-1) ?? null;
    const added =
      start !== null && newest !== null
        ? {
            functions:
              start.functions === null || newest.functions === null
                ? null
                : newest.functions - start.functions,
            points: (newest.points ?? 0) - (start.points ?? 0),
            from: iso(start.gradedAt ?? start.finishedAt),
            through: iso(newest.gradedAt ?? newest.finishedAt),
            coversWindow: before !== null,
          }
        : null;
    functionsAdded =
      functionsAdded === null || added?.functions == null ? null : functionsAdded + added.functions;
    pointsAdded = pointsAdded === null || added === null ? null : pointsAdded + added.points;
    coversWindow = coversWindow && added?.coversWindow === true;
    return {
      repo,
      before: before === null ? null : gradeOf(before),
      grades: grades.map(gradeOf),
      unread: kept
        .filter((row) => row.unread !== null && row.startedAt >= from)
        .map((row) => ({
          commit: row.commit,
          startedAt: iso(row.startedAt),
          reason: row.unread ?? "",
        })),
      added,
    };
  });
  const why = new Map(
    db
      .query<{ repo: string; unread: string | null }, []>(
        "SELECT repo, unread FROM experiment_grade_repos"
      )
      .all()
      .map(({ repo, unread }) => [repo.slice(repo.indexOf("/") + 1), unread])
  );
  const missingText = missing
    .map((name) => {
      const unread = why.get(name);
      if (unread === undefined)
        return `${name} (no merged pull request of it is known, so it was not read)`;
      return unread === null ? `${name} (it ran no grade in the window)` : `${name} (${unread})`;
    })
    .join("; ");
  const reason =
    missing.length > 0
      ? `no grade is kept of ${missingText}`
      : listed.some((repository) => repository.added === null)
        ? "the window holds no readable grade of a repository: see its unread runs"
        : null;
  return { repositories: listed, functionsAdded, pointsAdded, coversWindow, reason };
}
