import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model";
import { type Bindings, iso, keptRead } from "../../selection";
import type { Experiment } from "./contract";
import { gradesSurface } from "./grades";

const repositoryExperiment = /^linux-exp-[a-z0-9-]+$/;

/** Whether an experiment names a repository of its own for the grades: `linux-exp-<id>`. */
export const namesRepository = (experiment: string) => repositoryExperiment.test(experiment);

/**
 * The repositories of the experiments for the grades, the one place that chooses them: a Linux
 * experiment `linux-exp-<id>` names the repository `<owner>/linux-exp-<id>`, with the owner from
 * `ACTIVITY_EXPERIMENT_REPOSITORY_OWNER`. `named` lists the experiments that name a repository,
 * `repositories` their full names (none while no owner is given), and `unnamed` says why the
 * experiments' grades are unknown, where they are: no owner is configured, or an experiment names
 * no repository. The merges do not use it.
 */
export function experimentRepositories(
  experiments: readonly string[],
  owner: string | undefined
): { named: string[]; repositories: string[]; unnamed: string | null } {
  const named = experiments.filter(namesRepository);
  const without = experiments.filter((id) => !namesRepository(id));
  const one = without.length === 1;
  let unnamed: string | null = null;
  if (owner === undefined)
    unnamed =
      "ACTIVITY_EXPERIMENT_REPOSITORY_OWNER names no owner of the experiments' repositories";
  else if (without.length > 0)
    unnamed = `${without.join(", ")} name${one ? "s" : ""} no repository of ${one ? "its" : "their"} own`;
  else if (named.length === 0) unnamed = "no experiment names a repository";
  return {
    named,
    repositories: owner === undefined ? [] : named.map((id) => `${owner}/${id}`),
    unnamed,
  };
}

type Graded = Experiment["graded"];
type Grade = NonNullable<Graded["repositories"][number]["before"]>;

interface Row {
  repo: string;
  commit: string;
  pushedAt: number;
  gradedAt: number;
  registered: number | null;
  functions: number | null;
  proofs: number | null;
  links: number | null;
  points: number | null;
}

const refused =
  "its run is not registered or not signed, so the grade registry does not vouch for it";
const unchecked = "whether the grade registry admits its run is not known yet";

function gradeOf(row: Row): Grade {
  return {
    commit: row.commit,
    pushedAt: iso(row.pushedAt),
    gradedAt: iso(row.gradedAt),
    functions: row.functions,
    proofs: row.proofs,
    links: row.links,
    points: row.points,
    reason: row.registered === 1 ? null : row.registered === 0 ? refused : unchecked,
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
 * window (or else the first in it) to the newest in it. The repositories are the experiments'
 * full names as `experimentRepositories` gives them with `owner`. A grade whose run the grade
 * registry does not admit, or whose admission is not known, shows no count and says why, and
 * leaves unknown each change and total it would be in. The totals are unknown while no owner is
 * configured, an experiment of the scope names no repository, or the registry names no grade of
 * a repository. The grades come only from the scoped grade read
 * `events.experiment_grade_facts_scoped(project, experiment_id, since, until)`, which is reserved
 * and not deployed or granted yet. No refresh step reads it yet, so every grade is unknown, with
 * the reason "no scoped grade read yet".
 */
export function readGraded(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  owner: string | undefined
): Graded {
  const preparation = surfacePreparation(db, gradesSurface);
  if (keptRead(preparation) === null)
    return unknownOf(
      preparation?.reason
        ? `the grades were not read: ${preparation.reason}`
        : "no scoped grade read yet"
    );
  const { repositories, unnamed } = experimentRepositories(experiments, owner);
  const rows = db
    .query<Row, Bindings>(
      `SELECT repo, commit_sha AS "commit", pushed_at AS pushedAt, graded_at AS gradedAt, registered,
         CASE WHEN registered = 1 THEN functions END AS functions,
         CASE WHEN registered = 1 THEN proofs END AS proofs,
         CASE WHEN registered = 1 THEN links END AS links,
         CASE WHEN registered = 1 THEN points END AS points
       FROM experiment_grades
       WHERE repo IN (SELECT value FROM json_each($repositories))
         AND pushed_at < $to
       ORDER BY repo, pushed_at, ci_run`
    )
    .all({ repositories: JSON.stringify(repositories), to });
  const byRepo = new Map<string, Row[]>();
  for (const row of rows) byRepo.set(row.repo, [...(byRepo.get(row.repo) ?? []), row]);
  const missing = repositories.filter((repo) => !byRepo.has(repo));
  const known = unnamed === null && missing.length === 0;
  let functionsAdded: number | null = known ? 0 : null;
  let pointsAdded: number | null = known ? 0 : null;
  let coversWindow = known;
  const notAdmitted = { refused: 0, unchecked: 0 };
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
      if (row.registered === 0) notAdmitted.refused += 1;
      else if (row.registered === null) notAdmitted.unchecked += 1;
    return {
      repo,
      before: before === null ? null : gradeOf(before),
      grades: grades.map(gradeOf),
      added,
    };
  });
  const gradeCount = (n: number) => `${n} grade${n === 1 ? "" : "s"}`;
  const reasons = [
    unnamed,
    missing.length > 0 ? `the grade registry names no grade of ${missing.join(", ")} yet` : null,
    notAdmitted.refused === 0
      ? null
      : `the grade registry does not vouch for ${gradeCount(notAdmitted.refused)}: not registered or not signed`,
    notAdmitted.unchecked === 0
      ? null
      : `whether the grade registry admits the runs of ${gradeCount(notAdmitted.unchecked)} is not known yet`,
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
