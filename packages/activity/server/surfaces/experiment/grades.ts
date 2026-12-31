import { z } from "zod";
import type { Migration } from "../../model";
import { type RefreshStep, SurfacePreparationError } from "../../model/surface-steps";
import {
  StoreAnswerError,
  StoreIncompleteError,
  type StoreReader,
  StoreResponseError,
  StoreUnavailableError,
} from "../../sources/store";
import { experimentIdsOf, generationMembers } from "./merges";
import { scopedHourPieces } from "./scoped-hours";
import { hourMs } from "./storage";

const gradesView = "events.experiment_grade_facts_scoped";
// The projection's times are `DateTime64(3, 'UTC')` (LINUX-2194 plan v418, line 304); reading each
// as epoch milliseconds keeps them exact, and a column of another type fails the read rather than
// being decoded as a time. `ci_run` is not read: it is the projection's own check that the result
// came from the grading job ("If a result exists, its `ci_run` must agree", line 306), and Activity
// has no form of it to verify.
const gradesSql = `SELECT kind, project, measure, experiment_id, run_key, state, reason,
  toUnixTimestamp64Milli(covered_from) AS covered_from,
  toUnixTimestamp64Milli(covered_until) AS covered_until,
  toUnixTimestamp64Milli(listed_at) AS listed_at, repository_id, repo, branch, \`commit\`,
  release_slug, release_commit, run_id, run_attempt,
  toUnixTimestamp64Milli(pushed_at) AS pushed_at, toUnixTimestamp64Milli(graded_at) AS graded_at,
  toUnixTimestamp64Milli(loaded_at) AS loaded_at, result_count, decision_url, grade_failed,
  checked, totals, evidence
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
// No repository ID, workflow run ID or attempt number is 0 or below.
const positive = integer.refine((value) => value > 0).nullable();
const instant = integer.refine((value) => Number.isFinite(new Date(value).getTime())).nullable();
const text = z.string().nullable();
// The projection sends null where a field does not apply or cannot be verified, so an empty name
// is a malformed answer, not an unknown one.
const word = z.string().min(1).nullable();
const attribution = z.object({
  project: z.string(),
  experiment_id: z.string(),
  measure: z.string().min(1),
  run_key: z.string().min(1),
  state: word,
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
    repository_id: positive,
    repo: word,
    branch: word.optional(),
    commit: word,
    release_slug: word.optional(),
    release_commit: word.optional(),
    run_id: positive,
    run_attempt: positive,
    pushed_at: instant,
    graded_at: instant,
    loaded_at: instant.optional(),
    result_count: integer.refine((value) => value >= 0).nullable(),
    decision_url: word.optional(),
    grade_failed: z.union([z.boolean(), z.literal(0), z.literal(1)]).nullable(),
    checked: z.record(z.string(), z.union([z.number(), z.string(), z.null()])),
    totals: z.record(z.string(), z.union([z.number(), z.string(), z.null()])).optional(),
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

const receiptPrefix = "grade-failure/v1:";
/** The cause of a failed scoped grade read, with the provider's numeric facts when available. */
const gradeFailureSchema = z.strictObject({
  kind: z.enum(["missing_function", "refused", "timeout", "corrupt_answer"]),
  httpStatus: z.int().min(100).max(599).optional(),
  clickHouseCode: z.int().nonnegative().optional(),
});
type GradeFailure = z.infer<typeof gradeFailureSchema>;
const receiptSchema = z.strictObject({ reason: z.string().min(1), failure: gradeFailureSchema });

function gradeFailure(reason: string, failure: GradeFailure): SurfacePreparationError {
  return new SurfacePreparationError(
    reason,
    `${receiptPrefix}${JSON.stringify({ reason, failure })}`
  );
}

/**
 * The reason in a scoped grade failure receipt, or the plain reason a failure with no receipt kept,
 * and whether the earlier read may still be served. A refusal leaves it unknown ("A piece that is
 * missing, refused or not covered makes that read unknown", INFRA-9398's API design), since the
 * caller may no longer be allowed what was kept ("Recheck revocation for both paths", LINUX-2194
 * plan v418, line 308). So does a receipt that does not parse, which cannot show it was not a
 * refusal and gives no text of its own, since that may be a provider's payload.
 */
export function gradeRefresh(
  saved: string | null | undefined
): { reason: string | null; keepsRead: true } | { reason: string; keepsRead: false } {
  if (!saved?.startsWith(receiptPrefix)) return { reason: saved ?? null, keepsRead: true };
  try {
    const parsed = receiptSchema.safeParse(JSON.parse(saved.slice(receiptPrefix.length)));
    if (parsed.success) {
      const { reason, failure } = parsed.data;
      return failure.kind === "refused"
        ? { reason, keepsRead: false }
        : { reason, keepsRead: true };
    }
  } catch {}
  return { reason: "the saved scoped grade failure could not be read", keepsRead: false };
}

function safeGradeError(error: unknown): SurfacePreparationError {
  const cause = error instanceof StoreUnavailableError ? error.cause : error;
  if (cause instanceof StoreResponseError) {
    const { status: httpStatus, clickHouseCode } = cause;
    const safeCode =
      clickHouseCode !== undefined && Number.isSafeInteger(clickHouseCode)
        ? clickHouseCode
        : undefined;
    const facts =
      safeCode === undefined ? { httpStatus } : { httpStatus, clickHouseCode: safeCode };
    const code = safeCode === undefined ? `HTTP ${httpStatus}` : `ClickHouse ${safeCode}`;
    if (clickHouseCode === 46 || clickHouseCode === 60) {
      const object = clickHouseCode === 46 ? "function" : "table";
      return gradeFailure(`the scoped grade read could not find its ${object} (${code})`, {
        kind: "missing_function",
        ...facts,
      });
    }
    if (
      clickHouseCode === 159 ||
      clickHouseCode === 209 ||
      (clickHouseCode === undefined && (httpStatus === 408 || httpStatus === 504))
    )
      return gradeFailure(`the scoped grade read timed out (${code})`, {
        kind: "timeout",
        ...facts,
      });
    const why = clickHouseCode === 241 ? " because it ran out of memory" : "";
    return gradeFailure(`the store refused the scoped grade read${why} (${code})`, {
      kind: "refused",
      ...facts,
    });
  }
  if (cause instanceof DOMException && cause.name === "TimeoutError")
    return gradeFailure("the scoped grade read timed out", { kind: "timeout" });
  if (
    cause instanceof StoreIncompleteError ||
    cause instanceof StoreAnswerError ||
    cause instanceof MalformedGradeAnswer
  )
    return gradeFailure("the store returned a malformed scoped grade answer", {
      kind: "corrupt_answer",
    });
  return new SurfacePreparationError(
    error instanceof StoreUnavailableError
      ? "the store did not answer the scoped grade read"
      : "the scoped grade refresh failed"
  );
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
 * Prepare only the configured project's experiments (`experimentIdsOf`). Whole-hour pieces cover
 * the refresh cut and the seven days that may supply a baseline. Any failed piece keeps the prior
 * write.
 */
export function gradesRefresh(store: StoreReader, project: string): RefreshStep {
  return {
    surface: gradesSurfaceOf(project),
    timeoutReceipt: (reason) =>
      gradeFailure(`the scoped grade refresh timed out: ${reason}`, { kind: "timeout" }),
    async prepare(cut, signal, { db, generation }) {
      const ids = experimentIdsOf(db, project, generationMembers(generation));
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
