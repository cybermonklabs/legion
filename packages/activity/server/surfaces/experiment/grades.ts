import type { Migration } from "../../model";

/**
 * The CI grades of the repository experiments, one row per graded commit of `main` with the
 * counts its grader checked and whether the grade registry admits its run (`registered`: 1 when
 * it does, 0 when its run is not registered or not signed, null while that is not known). No
 * refresh step fills `experiment_grades` yet: the grades come only from LINUX-2194's scoped grade
 * read (`v-experiment-grade-reads`), never from the store's raw grade table, so until a step of
 * this surface keeps a write the grades read unknown. The surface is named for that read, not
 * `experiment-grades`, the raw-table step's name, whose preparation a read model kept across
 * deploys can still hold.
 */
export const gradesSurface = "experiment-grade-reads";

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
        ADD COLUMN registered INTEGER CHECK (registered IN (0, 1));
    `,
  },
];
