import type { Migration } from "../../model";

/**
 * The surface name of the scoped grade read
 * `events.experiment_grade_facts_scoped(project, experiment_id, since, until)`, which is reserved
 * and not deployed or granted yet. No refresh step prepares it, and `readGraded` reads no
 * preparation, so the grades read unknown with "no scoped grade read yet". It is not
 * `experiment-grades`, under which a read model kept across deploys can still hold a preparation.
 */
export const gradesSurface = "experiment-grade-reads";

/**
 * The grades table, which no read uses; its migrations stay so that a read model kept across
 * deploys keeps one history. `experiment.004` keeps its first text, which gave `registered` the
 * default 0. `experiment.006` makes `registered` nullable and sets it to null in each row it
 * keeps, since a 0 there cannot be told from that default; a model whose `experiment.004` already
 * made it nullable is left as it is.
 */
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
  {
    id: "experiment.006",
    sql: `
      CREATE TABLE experiment_grades_next (
        repo TEXT NOT NULL, ci_run TEXT NOT NULL, commit_sha TEXT NOT NULL,
        pushed_at INTEGER NOT NULL, graded_at INTEGER NOT NULL,
        functions INTEGER, proofs INTEGER, links INTEGER, points INTEGER, verified_bytes INTEGER,
        registered INTEGER CHECK (registered IN (0, 1)),
        PRIMARY KEY (repo, ci_run, commit_sha)
      ) WITHOUT ROWID, STRICT;
      INSERT INTO experiment_grades_next
        SELECT repo, ci_run, commit_sha, pushed_at, graded_at, functions, proofs, links, points,
          verified_bytes, NULL
        FROM experiment_grades;
      DROP TABLE experiment_grades;
      ALTER TABLE experiment_grades_next RENAME TO experiment_grades;
      CREATE INDEX experiment_grades_pushed ON experiment_grades (repo, pushed_at);
    `,
    presentWhen: `SELECT 1 FROM pragma_table_info('experiment_grades')
      WHERE name = 'registered' AND "notnull" = 0`,
  },
];
