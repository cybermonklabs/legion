import type { Migration } from "../../model";

/**
 * The CI grades of the repository experiments, one row per graded commit with the counts its
 * grader checked and whether the grade registry admits its run (`registered`: 1 when it does, 0
 * when its run is not registered or not signed, null while that is not known). The grades come
 * only from the scoped grade read
 * `events.experiment_grade_facts_scoped(project, experiment_id, since, until)`, which is reserved
 * and not deployed or granted yet, never from the store's raw grade table. No refresh step reads
 * it yet, so they read unknown with "no scoped grade read yet". The
 * surface `experiment-grade-reads` is named for the scoped grade read, not `experiment-grades`: a
 * read model kept across deploys can still hold a preparation under that name.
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
