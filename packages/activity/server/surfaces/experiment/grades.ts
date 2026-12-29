import { z } from "zod";
import type { Migration } from "../../model";
import type { RefreshStep } from "../../model/surface-steps";
import {
  StoreIncompleteError,
  type StoreReader,
  StoreResponseError,
  StoreUnavailableError,
} from "../../sources/store";
import { experimentIdOf } from "./merges";
import { scopedHourPieces } from "./scoped-hours";
import { hourMs } from "./storage";

const gradesView = "events.experiment_grade_facts_scoped";
const gradesSql = `SELECT kind, project, measure, experiment_id, run_key, state, reason,
  covered_from, covered_until, listed_at, repository_id, repo, branch, \`commit\`, release_slug,
  release_commit, run_id, run_attempt, pushed_at, graded_at, loaded_at, decision_url,
  grade_failed, checked, totals, evidence
FROM ${gradesView}
  (project = {project:String}, experiment_id = {experiment_id:String},
    since = {since:Int64}, until = {until:Int64})`;

export const gradesSurface = "experiment-grade-reads";
export const gradesSurfaceOf = (project: string) => `${gradesSurface}:${project}`;
export const gradeBaselineMs = 168 * hourMs;

/**
 * Keep the original grade migrations for existing read models. Scoped grade answers use only
 * the project-bound pieces added in experiment.013.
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
  {
    id: "experiment.013",
    sql: `
      CREATE TABLE experiment_scoped_grade_pieces (
        project TEXT NOT NULL, experiment_id TEXT NOT NULL,
        since INTEGER NOT NULL, until INTEGER NOT NULL CHECK (since < until),
        rows TEXT NOT NULL CHECK (json_type(rows) = 'array'),
        PRIMARY KEY (project, experiment_id, since)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

const integer = z.preprocess(
  (value) => (typeof value === "string" && /^-?\d+$/.test(value) ? Number(value) : value),
  z.int()
);
const instant = integer.refine((value) => Number.isFinite(new Date(value).getTime())).nullable();
const text = z.string().nullable();
const attribution = z.object({
  project: z.string(),
  experiment_id: z.string(),
  measure: z.string().min(1),
  run_key: z.string().min(1),
  state: text,
  reason: text,
});
const rows = z.discriminatedUnion("kind", [
  attribution.extend({
    kind: z.literal("coverage"),
    covered_from: instant,
    covered_until: instant,
    listed_at: instant,
  }),
  attribution.extend({
    kind: z.literal("grade"),
    repository_id: z.union([z.int().positive(), z.string().regex(/^[1-9]\d*$/)]).nullable(),
    repo: text,
    commit: text,
    run_id: text,
    run_attempt: integer.nullable(),
    pushed_at: instant,
    graded_at: instant,
    grade_failed: z.union([z.boolean(), z.literal(0), z.literal(1)]).nullable(),
    checked: z.record(z.string(), z.union([z.number(), z.string(), z.null()])),
    evidence: z.record(z.string(), text),
  }),
]);

export type GradeFact = z.infer<typeof rows>;

interface Piece {
  experimentId: string;
  since: number;
  until: number;
}

class MalformedGradeAnswer extends Error {
  constructor() {
    super("The activity store returned a malformed scoped grade answer.");
  }
}

function decode(raw: unknown, project: string, piece: Piece): GradeFact {
  const parsed = rows.safeParse(raw);
  if (!parsed.success) throw new MalformedGradeAnswer();
  const row = parsed.data;
  if (row.project !== project || row.experiment_id !== piece.experimentId)
    throw new MalformedGradeAnswer();
  if (
    row.kind === "grade" &&
    (row.pushed_at === null || row.pushed_at < piece.since || row.pushed_at >= piece.until)
  )
    throw new MalformedGradeAnswer();
  if (
    row.kind === "coverage" &&
    row.covered_from !== null &&
    row.covered_until !== null &&
    row.covered_from > row.covered_until
  )
    throw new MalformedGradeAnswer();
  return row;
}

function safeGradeError(error: unknown): Error {
  const cause = error instanceof StoreUnavailableError ? error.cause : error;
  if (cause instanceof StoreResponseError)
    return new StoreResponseError(cause.status, cause.clickHouseCode);
  if (cause instanceof Error && cause.name === "TimeoutError") return new StoreResponseError(504);
  if (error instanceof StoreUnavailableError) return new StoreUnavailableError(undefined);
  if (
    error instanceof StoreIncompleteError ||
    error instanceof MalformedGradeAnswer ||
    error instanceof SyntaxError ||
    (error instanceof Error && error.message.startsWith("The activity store returned"))
  )
    return new MalformedGradeAnswer();
  return new Error("The scoped grade read failed.");
}

async function readPiece(store: StoreReader, project: string, piece: Piece, signal: AbortSignal) {
  const params = {
    project,
    experiment_id: piece.experimentId,
    since: piece.since,
    until: piece.until,
  };
  const answer: GradeFact[] = [];
  let runKey: string | undefined;
  for await (const row of store(
    gradesSql,
    params,
    (raw) => decode(raw, project, piece),
    signal,
    15
  )) {
    if (runKey !== undefined && row.run_key !== runKey) throw new MalformedGradeAnswer();
    runKey = row.run_key;
    answer.push(row);
  }
  return { runKey, rows: JSON.stringify(answer) };
}

/**
 * Prepare only the configured project's launcher labels. Whole-hour pieces cover the refresh
 * cut and the seven days that may supply a baseline. Any failed piece keeps the prior write.
 */
export function gradesRefresh(store: StoreReader, project: string): RefreshStep {
  return {
    surface: gradesSurfaceOf(project),
    async prepare(cut, signal, { db }) {
      const ids = db
        .query<{ id: string }, []>(
          "SELECT DISTINCT experiment_id AS id FROM experiment_memberships ORDER BY id"
        )
        .all()
        .flatMap(({ id }) => experimentIdOf(db, id).experimentId ?? []);
      const startHour = Math.floor(cut.from / hourMs) * hourMs;
      const pieces = [
        ...scopedHourPieces(startHour - gradeBaselineMs, startHour),
        ...scopedHourPieces(cut.from, cut.to),
      ];
      const reads = ids.flatMap((experimentId) =>
        pieces.map((piece) => ({ experimentId, ...piece }))
      );
      const answers: { piece: Piece; rows: string }[] = [];
      const currentRunKeys = new Map<string, string>();
      const stop = new AbortController();
      const readSignal = AbortSignal.any([signal, stop.signal]);
      let next = 0;
      await Promise.all(
        Array.from({ length: Math.min(4, reads.length) }, async () => {
          for (let piece = reads[next++]; piece && !readSignal.aborted; piece = reads[next++]) {
            try {
              const { runKey, rows } = await readPiece(store, project, piece, readSignal);
              if (piece.since >= startHour && runKey !== undefined) {
                const priorKey = currentRunKeys.get(piece.experimentId);
                if (priorKey !== undefined && priorKey !== runKey) throw new MalformedGradeAnswer();
                currentRunKeys.set(piece.experimentId, runKey);
              }
              answers.push({ piece, rows });
            } catch (error) {
              readSignal.throwIfAborted();
              const failure = safeGradeError(error);
              stop.abort(failure);
              throw failure;
            }
          }
        })
      );
      return (writer) => {
        writer.run("DELETE FROM experiment_scoped_grade_pieces WHERE project = ?", [project]);
        const insert = writer.query(
          "INSERT INTO experiment_scoped_grade_pieces VALUES (?, ?, ?, ?, ?)"
        );
        for (const { piece, rows } of answers)
          insert.run(project, piece.experimentId, piece.since, piece.until, rows);
        return undefined;
      };
    },
  };
}
