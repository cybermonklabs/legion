import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { Params, StoreReader } from "../../sources/store";

/**
 * The CI grades of the repository experiments, as the telemetry pipeline loads them into the store
 * (`events.graded_runs`): each graded commit of `main`, with the counts its grader checked and
 * whether the grade registry admits its run (`events.main_grade_run_registrations`, which admits
 * only a signed run). The page reads them and computes none of them. A repository the registry
 * names no grade of shows its grades as unknown, with that reason.
 */
export const gradesSurface = "experiment-grades";

export const gradeMigrations: readonly Migration[] = [
  {
    id: "experiment.002",
    sql: `
      CREATE TABLE experiment_grades (
        repo TEXT NOT NULL, ci_run TEXT NOT NULL, commit_sha TEXT NOT NULL,
        pushed_at INTEGER NOT NULL, graded_at INTEGER NOT NULL,
        functions INTEGER, proofs INTEGER, links INTEGER, points INTEGER, verified_bytes INTEGER,
        PRIMARY KEY (repo, ci_run, commit_sha)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_grades_pushed ON experiment_grades (repo, pushed_at);
    `,
  },
  {
    id: "experiment.004",
    sql: `
      ALTER TABLE experiment_grades
        ADD COLUMN registered INTEGER NOT NULL DEFAULT 0 CHECK (registered IN (0, 1));
    `,
  },
];

const dayMs = 86_400_000;
const executionSeconds = 120;

/**
 * Each grade of `main` of the named repositories pushed at or after `{since}`, newest load of
 * each, with 1 as `registered` when the grade registry admits its run.
 */
export const gradesSql = `/* experiment:grades */
  SELECT repository AS repo, ci_run AS ciRun, commit,
    toUnixTimestamp64Milli(pushed_at) AS pushedAt, toUnixTimestamp64Milli(graded_at) AS gradedAt,
    checked['built.functions'] AS functions, checked['built.proofs'] AS proofs,
    checked['built.links'] AS links, checked['points'] AS points,
    checked['built.verified_bytes'] AS verifiedBytes,
    (result_object, generation) IN (
      SELECT result_object, result_generation FROM events.main_grade_run_registrations
    ) AS registered
  FROM events.graded_runs FINAL
  WHERE extract(repository, '[^/]+$') IN {repositories:Array(String)} AND branch = 'main'
    AND pushed_at >= fromUnixTimestamp64Milli({since:Int64})
  ORDER BY repo, pushedAt, ciRun`;

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const count = z.number().nullable().pipe(z.number().int().nonnegative().nullable());
const gradeRow = z.object({
  repo: z.string().min(1),
  ciRun: z.string().min(1),
  commit: z.string().min(1),
  pushedAt: integer,
  gradedAt: integer,
  functions: count,
  proofs: count,
  links: count,
  points: count,
  verifiedBytes: count,
  registered: integer.pipe(z.int().min(0).max(1)),
});
export type GradeRow = z.output<typeof gradeRow>;

function decodeGrade(raw: unknown): GradeRow {
  const parsed = gradeRow.safeParse(raw);
  if (!parsed.success)
    throw new Error("The activity store returned an invalid experiment grade row.");
  return parsed.data;
}

/** The names of the repository experiments that have members: `linux-exp-…`. */
function experimentRepositories(db: Database) {
  return db
    .query<{ id: string }, []>(
      "SELECT DISTINCT experiment_id AS id FROM experiment_memberships WHERE experiment_id LIKE 'linux-exp-%' ORDER BY id"
    )
    .all()
    .map(({ id }) => id);
}

/**
 * Deletes the grades of every repository the store hides (`hidden_repositories`, names as
 * `<owner>/<repo>`, compared without case), synchronously, in `experiment_grades` only. The grades
 * step attaches it as its `dropHidden` once `RefreshStep` has that hook.
 */
export function dropHiddenGrades(db: Database): void {
  db.run(
    "DELETE FROM experiment_grades WHERE lower(repo) IN (SELECT lower(repository) FROM hidden_repositories)"
  );
}

export function gradesRefresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: gradesSurface,
      async prepare(cut, signal, { db }): Promise<WriteGeneration> {
        const since = cut.from - dayMs;
        const repositories = experimentRepositories(db);
        const rows: GradeRow[] = [];
        if (repositories.length > 0) {
          const params: Params = { repositories, since };
          for await (const row of store(gradesSql, params, decodeGrade, signal, executionSeconds))
            rows.push(row);
        }
        return (writer) => {
          writer.run("DELETE FROM experiment_grades");
          const insert = writer.query(
            `INSERT OR REPLACE INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at,
               functions, proofs, links, points, verified_bytes, registered)
             VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
          );
          for (const row of rows)
            insert.run(
              row.repo,
              row.ciRun,
              row.commit,
              row.pushedAt,
              row.gradedAt,
              row.functions,
              row.proofs,
              row.links,
              row.points,
              row.verifiedBytes,
              row.registered
            );
          return undefined;
        };
      },
    },
  ];
}
