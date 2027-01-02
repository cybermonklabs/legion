import type { Database } from "bun:sqlite";
import { pushMarks, recordMetrics, type StoredMetric } from "../../../shared/experiment-record";
import {
  type Migration,
  type RefreshStep,
  surfacePreparation,
  type WriteGeneration,
} from "../../model";
import { type ExperimentMembers, publishedExperimentMembers } from "../../model/surface-steps";
import { iso } from "../../selection";
import {
  answerNamesExperiment,
  experimentOf,
  type MlflowReader,
  type RunRecord,
  recordInWindow,
} from "../../sources/mlflow";
import type { Experiment, GraderCount } from "./contract";
import type { GradePushes, ListedPush } from "./graded";
import { gradeBaselineMs } from "./grades";
import { experimentIdOf, generationMembers } from "./merges";

/**
 * The model's copy of the record each experiment keeps of itself in MLflow, read whole for every
 * experiment of the read model that has one (`recordExperimentOf`). Times are Unix milliseconds.
 * The tool shows these values as they are recorded. The delivered proofs are the change of the
 * grader's own counts between two pushes (`graderCountsOf`), and nothing else is computed.
 *
 * `experiment_record_runs` holds the run of each such experiment: the read model's `experiment`,
 * the `record_experiment` the record is kept under, and the run's `run_id`, `run_name` and
 * `repository`, each null where MLflow names no single run. The repository is the run's own tag,
 * kept for audit: it selects no merge, no grade and nothing else.
 *
 * `experiment_record_readings` holds one row for each metric and each push mark (`pushMarks`) of
 * each reading of that run: its `at`, its `step` and the `value` as MLflow gives it. A metric with
 * no point at a reading has no row, which is not the same as a recorded 0.
 *
 * `experiment_record_status` holds `observed_at`, the time of the last good read, which the run
 * and its readings come from (the readings at or before that time); `answer_reason`, why that
 * read's record is unknown when MLflow's own answer was the cause (an `answer` failure), null
 * when it gave the readings; and the last
 * failure: `failed_at`, `reason`, `failure` and, for a `read` failure, `failed_record`, the ID the
 * failed read asked MLflow for. A `read` failure (no credential, a refusal, an
 * answer the reader cannot use, or a read the refresh's time ended) leaves the run, its readings,
 * `observed_at` and `answer_reason` as they are, so the last good record stays; it stores the run
 * it names only where no run is stored. An `answer` failure is a good read: it replaces the
 * record, the run keeps what the search found and the readings go.
 *
 * `experiment.record.002` adds `answer_reason`, and `experiment.record.003` adds `failed_record`,
 * to a model whose `experiment.019` ran before that column was part of it; on every other model
 * the column is already there and each changes nothing.
 */
export const recordMigrations: readonly Migration[] = [
  {
    id: "experiment.019",
    sql: `
      CREATE TABLE experiment_record_runs (
        experiment TEXT NOT NULL, record_experiment TEXT NOT NULL,
        run_id TEXT, run_name TEXT, repository TEXT,
        PRIMARY KEY (experiment)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_record_readings (
        experiment TEXT NOT NULL, at INTEGER NOT NULL, step INTEGER NOT NULL,
        metric TEXT NOT NULL, value REAL NOT NULL,
        PRIMARY KEY (experiment, at, step, metric)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_record_status (
        experiment TEXT NOT NULL, observed_at INTEGER, failed_at INTEGER, reason TEXT,
        failure TEXT CHECK (failure IS NULL OR failure IN ('read', 'answer')), answer_reason TEXT,
        failed_record TEXT,
        PRIMARY KEY (experiment)
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "experiment.record.002",
    sql: "ALTER TABLE experiment_record_status ADD COLUMN answer_reason TEXT;",
    presentWhen:
      "SELECT 1 FROM pragma_table_info('experiment_record_status') WHERE name = 'answer_reason'",
  },
  {
    id: "experiment.record.003",
    sql: "ALTER TABLE experiment_record_status ADD COLUMN failed_record TEXT;",
    presentWhen:
      "SELECT 1 FROM pragma_table_info('experiment_record_status') WHERE name = 'failed_record'",
  },
];

export const recordSurface = "experiment-record";
/**
 * Experiments read at the same time. One experiment's record takes one request for each metric and
 * push mark it reads and one for the run's search, and each refresh one or two more for its
 * credential.
 */
const readsAtOnce = 4;
/** The time the reads leave the step for its write. */
const writeMs = 5_000;
/**
 * The reading rows one refresh writes at most. Each row takes a few microseconds to write, and the
 * step's write must end inside the time the reads leave it (`writeMs`), or the refresh drops every
 * read it made. So a refresh starts no read once the reads it holds have this many rows.
 */
const writeRows = 400_000;
const budgetReason =
  "the read of this experiment's record did not finish before the refresh's time ran out";

/** Where the record of an experiment of the read model is kept, or why the tool reads none. */
export type RecordExperiment = { record: string; reason: null } | { record: null; reason: string };

/**
 * The MLflow experiment ID that the record of an experiment of the read model is kept under: the
 * one place that chooses it. A launcher experiment, or a project's label (`<KEY>/experiment:<id>`),
 * keeps it under its ID, as `experimentIdOf` gives it. A repository experiment `linux-exp-<id>`, named before the launcher labelled its
 * sessions, keeps it under `<id>` (`experimentOf`). The tool reads no record of any other.
 * `members` selects the membership rows that decide it, as for `experimentIdOf`.
 */
export function recordExperimentOf(
  db: Database,
  experiment: string,
  members: ExperimentMembers = publishedExperimentMembers
): RecordExperiment {
  const launched = experimentIdOf(db, experiment, members);
  if (launched.experimentId !== null) return { record: launched.experimentId, reason: null };
  const named = experimentOf(experiment);
  if (named !== null) return { record: named, reason: null };
  return {
    record: null,
    reason: `${launched.reason}; it has no linux-exp- name with an experiment ID either, so its record is not read`,
  };
}

interface Asked {
  /** The experiment the record is kept under. */
  record: string;
  /** The read model's experiments whose record that is. */
  experiments: string[];
  /** The oldest of their last read attempts, good or failed; null when one was never tried. */
  lastTried: number | null;
  /** The oldest of their last good reads; null when one has none. */
  lastRead: number | null;
}
type Result = (Asked & { answer: RunRecord }) | (Asked & { answer: null; reason: string });

async function readOne(
  reader: MlflowReader,
  asked: Asked,
  signals: { read: AbortSignal; refresh: AbortSignal; budget: AbortSignal }
): Promise<Result> {
  try {
    return { ...asked, answer: await reader.readRecord(asked.record, signals.read) };
  } catch (error) {
    signals.refresh.throwIfAborted();
    if (signals.budget.aborted) return { ...asked, answer: null, reason: budgetReason };
    throw error;
  }
}

/**
 * One entry for each ID a record is kept under, in the order the refresh reads them: an ID never
 * tried first, then the ID whose last attempt, good or failed, is oldest; between equal attempts,
 * the one whose last good read is oldest, or that has none, and then by ID. A refresh can end
 * before it reads every record, and this order starts the next where it ended, so each record is
 * read in turn; a read that fails or never finishes goes to the back too, so it cannot keep the
 * others waiting.
 */
function readQueue(db: Database, members: ExperimentMembers): Asked[] {
  const lastOf = db.query<{ tried: number | null; read: number | null }, [string]>(
    `SELECT max(coalesce(observed_at, failed_at), coalesce(failed_at, observed_at)) AS tried,
       observed_at AS read
     FROM experiment_record_status WHERE experiment = ?`
  );
  const oldest = (a: number | null, b: number | null) =>
    a === null || b === null ? null : Math.min(a, b);
  const byRecord = new Map<string, Asked>();
  for (const { id } of db
    .query<{ id: string }, []>(`SELECT DISTINCT experiment_id AS id FROM (${members})`)
    .all()) {
    const { record } = recordExperimentOf(db, id, members);
    if (record === null) continue;
    const last = lastOf.get(id);
    const tried = last?.tried ?? null;
    const read = last?.read ?? null;
    const asked = byRecord.get(record);
    if (!asked)
      byRecord.set(record, { record, experiments: [id], lastTried: tried, lastRead: read });
    else {
      asked.experiments.push(id);
      asked.lastTried = oldest(asked.lastTried, tried);
      asked.lastRead = oldest(asked.lastRead, read);
    }
  }
  // A read time is a time after 1970, so -1 puts a record never tried or read before the rest.
  return [...byRecord.values()].sort(
    (a, b) =>
      (a.lastTried ?? -1) - (b.lastTried ?? -1) ||
      (a.lastRead ?? -1) - (b.lastRead ?? -1) ||
      (a.record < b.record ? -1 : 1)
  );
}

const recordTables = [
  "experiment_record_runs",
  "experiment_record_readings",
  "experiment_record_status",
] as const;

function writeRecords(db: Database, results: readonly Result[], observedAt: number) {
  const putRun = db.query(
    `INSERT INTO experiment_record_runs VALUES (?1, ?2, ?3, ?4, ?5)
     ON CONFLICT (experiment) DO UPDATE
       SET record_experiment = ?2, run_id = ?3, run_name = ?4, repository = ?5`
  );
  const nameRun = db.query(
    "INSERT INTO experiment_record_runs VALUES (?1, ?2, ?3, ?4, ?5) ON CONFLICT (experiment) DO NOTHING"
  );
  const dropReadings = db.query("DELETE FROM experiment_record_readings WHERE experiment = ?");
  const putReading = db.query("INSERT INTO experiment_record_readings VALUES (?, ?, ?, ?, ?)");
  const putStatus = db.query(
    `INSERT INTO experiment_record_status
       (experiment, observed_at, failed_at, reason, failure, answer_reason, failed_record)
     VALUES (?1, ?2, NULL, ?3, ?4, ?3, NULL)
     ON CONFLICT (experiment) DO UPDATE SET observed_at = ?2, failed_at = NULL, reason = ?3,
       failure = ?4, answer_reason = ?3, failed_record = NULL`
  );
  const keepRecord = db.query(
    `INSERT INTO experiment_record_status
       (experiment, observed_at, failed_at, reason, failure, answer_reason, failed_record)
     VALUES (?1, NULL, ?2, ?3, 'read', NULL, ?4)
     ON CONFLICT (experiment) DO UPDATE
       SET failed_at = ?2, reason = ?3, failure = 'read', failed_record = ?4`
  );
  for (const result of results)
    for (const experiment of result.experiments) {
      const { answer } = result;
      if (answer === null) {
        keepRecord.run(experiment, observedAt, result.reason, result.record);
        continue;
      }
      if (answer.state === "unknown" && answer.failure === "read") {
        if (answer.runId !== null)
          nameRun.run(experiment, result.record, answer.runId, answer.runName, answer.repository);
        keepRecord.run(experiment, observedAt, answer.reason, result.record);
        continue;
      }
      putRun.run(experiment, result.record, answer.runId, answer.runName, answer.repository);
      dropReadings.run(experiment);
      if (answer.state === "read")
        for (const reading of answer.readings) {
          if (reading.at > observedAt) continue;
          for (const [metric, value] of Object.entries(reading.values))
            putReading.run(experiment, reading.at, reading.step, metric, value);
        }
      putStatus.run(
        experiment,
        observedAt,
        answer.state === "read" ? null : answer.reason,
        answer.state === "read" ? null : "answer"
      );
    }
  // After the writes, so an experiment this refresh still read from the last generation's members
  // goes too; a read model with no experiment member at all keeps what it has.
  for (const table of recordTables)
    db.run(
      `DELETE FROM ${table}
       WHERE experiment NOT IN (SELECT experiment_id FROM experiment_memberships)
         AND EXISTS (SELECT 1 FROM experiment_memberships)`
    );
}

/** The reading rows that `writeRecords` writes for one result stamped `observedAt`. */
function rowsOf(result: Result, observedAt: number): number {
  if (result.answer?.state !== "read") return 0;
  let rows = 0;
  for (const reading of result.answer.readings)
    if (reading.at <= observedAt) rows += Object.keys(reading.values).length;
  return rows * result.experiments.length;
}

/**
 * Reads the record of every experiment of the read model that has one (`recordExperimentOf`),
 * once for each ID, four at a time, in the order `readQueue` gives, and replaces the model's copy
 * of each. Each refresh reads with a new reader from `readers`, so the reads of one refresh share
 * one credential and the next refresh gets its own. The reads stop early enough to leave the
 * step's write inside the refresh's budget, and start no read once the reads they hold fill one
 * write (`rowsPerWrite`). An experiment whose read the refresh's time ends keeps its last good
 * record and the time of that read, as after any failed read; one whose read does not start,
 * because the time ran out or the write is full, keeps its stored record and status unchanged.
 * One experiment's failure leaves the others.
 */
export function recordRefresh(
  readers: () => MlflowReader,
  { rowsPerWrite = writeRows }: { rowsPerWrite?: number | undefined } = {}
): RefreshStep {
  return {
    surface: recordSurface,
    needsStoreReplica: false,
    async prepare(cut, signal, { db, generation, budgetEndsAt }): Promise<WriteGeneration> {
      const reader = readers();
      // The refresh's own observation time stamps the record, as it stamps the surface's state.
      // The record keeps only the readings at or before it, so it says what MLflow held then; a
      // reading logged while the refresh reads waits for the next refresh.
      const stamp = cut.observedAt ?? cut.to;
      const experiments = readQueue(db, generationMembers(generation));
      const left = budgetEndsAt - Date.now();
      const budget = new AbortController();
      const timer = setTimeout(
        () => budget.abort(),
        Math.max(0, left - Math.min(writeMs, Math.floor(left / 2)))
      );
      const signals = {
        read: AbortSignal.any([signal, budget.signal]),
        refresh: signal,
        budget: budget.signal,
      };
      const results: Result[] = [];
      let next = 0;
      let rows = 0;
      try {
        await Promise.all(
          Array.from({ length: Math.min(readsAtOnce, experiments.length) }, async () => {
            while (rows < rowsPerWrite && !signals.read.aborted) {
              const asked = experiments[next++];
              if (!asked) return;
              const result = await readOne(reader, asked, signals);
              results.push(result);
              rows += rowsOf(result, stamp);
            }
          })
        );
      } finally {
        clearTimeout(timer);
      }
      return (writer) => {
        writeRecords(writer, results, stamp);
        return undefined;
      };
    },
  };
}

type ExperimentRecord = Experiment["record"];
type RecordRun = ExperimentRecord["runs"][number];
type ReadingValues = RecordRun["readings"][number]["values"];
/** A reading's values as stored: the metrics it shows and the push marks. */
type StoredValues = Partial<Record<StoredMetric, number>>;

interface RunRow {
  recordExperiment: string;
  runId: string | null;
  runName: string | null;
  repository: string | null;
}
interface StatusRow {
  observedAt: number | null;
  reason: string | null;
  failure: "read" | "answer" | null;
  answerReason: string | null;
  /** The ID a `read` failure asked MLflow for. */
  failedRecord: string | null;
}

const neverRead = "its record is not read yet";
const stored: ReadonlySet<string> = new Set<string>([...recordMetrics, ...pushMarks]);

/** The metrics of a stored reading that the record shows: every value but the push marks. */
function shownValues(values: StoredValues): ReadingValues {
  const shown: ReadingValues = {};
  for (const metric of recordMetrics) {
    const value = values[metric];
    if (value !== undefined) shown[metric] = value;
  }
  return shown;
}

/**
 * The stored record of each selected experiment over `[from, to)`, with the source that feeds it
 * and nothing else. A reading at `to` is outside the window. The readings are as stored: nothing
 * here adds, scales or compares them, and an experiment with no reading in the window reads
 * unknown with its reason, never 0. Two selected experiments that keep one record show it once.
 *
 * A stored record holds what MLflow held when the refresh read it, and nothing after. Where the
 * window ends after that read, each reason says what the read found and when, and the source's
 * reason names the read's time, so no reason states an absence in time the tool did not read.
 * The source's reason also holds each failed read of a selected experiment and a failure of the
 * record's whole refresh step.
 *
 * `proofs` is the grader's counts over the window (`graderCountsOf`) from the one record the
 * selection keeps, at the pushes the CI grade listing names (`listed`); a selection that keeps
 * none, or more than one, has them unknown.
 */
export function readExperimentRecord(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  listed: GradePushes
): {
  record: ExperimentRecord;
  source: Experiment["sources"]["record"];
  proofs: Experiment["proofs"];
} {
  const runOf = db.query<RunRow, [string]>(
    `SELECT record_experiment AS recordExperiment, run_id AS runId, run_name AS runName, repository
     FROM experiment_record_runs WHERE experiment = ?`
  );
  const statusOf = db.query<StatusRow, [string]>(
    `SELECT observed_at AS observedAt, reason, failure, answer_reason AS answerReason,
       failed_record AS failedRecord
     FROM experiment_record_status WHERE experiment = ?`
  );
  // The window's readings, the newest one before it, which the reason names, and those of the
  // seven days before it, which the grader counts start from.
  const readingsOf = db.query<
    { at: number; step: number; metric: string; value: number },
    [string, number, number, number]
  >(
    `SELECT at, step, metric, value FROM experiment_record_readings
     WHERE experiment = ?1 AND at < ?3 AND at >= min(?4, coalesce(
       (SELECT max(at) FROM experiment_record_readings WHERE experiment = ?1 AND at < ?2), ?2))
     ORDER BY at, step, metric`
  );
  const counted: Experiment["proofs"][] = [];
  const runs: RecordRun[] = [];
  const stepFailure = surfacePreparation(db, recordSurface)?.reason ?? null;
  const notCurrent: string[] = stepFailure === null ? [] : [stepFailure];
  let observedAt: number | null = null;
  let version: number | null = null;
  // Two selected experiments that keep one record show it once, from the one whose read the model
  // holds, the newest; an experiment that keeps no record is always its own entry.
  const chosen = new Map<
    string,
    {
      experiment: string;
      status: StatusRow | null;
      run: RunRow | null;
      resolved: RecordExperiment;
      recordExperiment: string;
    }
  >();
  const readOf = (status: StatusRow | null) => (status === null ? -2 : (status.observedAt ?? -1));
  for (const experiment of experiments) {
    const status = statusOf.get(experiment) ?? null;
    const run = runOf.get(experiment) ?? null;
    const resolved = recordExperimentOf(db, experiment);
    const record = run?.recordExperiment ?? resolved.record;
    // Every selected experiment's failed read is noted, named by the ID that read asked MLflow
    // for, also when another experiment's entry shows the record.
    if (status?.failure === "read" && status.reason !== null)
      notCurrent.push(`${status.failedRecord ?? record ?? experiment}: ${status.reason}`);
    const key = record ?? `\u0000${experiment}`;
    const held = chosen.get(key);
    if (!held || readOf(status) > readOf(held.status))
      chosen.set(key, {
        experiment,
        status,
        run,
        resolved,
        recordExperiment: record ?? experiment,
      });
  }
  // Each run's line in the whole record's reason names its experiment once, decided by the code
  // that wrote the reason, never by its words: the reason of an experiment that keeps no record
  // (`recordExperimentOf`) and the reader's answers that name the experiment
  // (`answerNamesExperiment`) stand alone; every other reason is named before it.
  const lines: string[] = [];
  for (const { experiment, status, run, resolved, recordExperiment } of chosen.values()) {
    if (!status) {
      const reason = resolved.reason ?? neverRead;
      const line = resolved.reason ?? `${recordExperiment}: ${neverRead}`;
      notCurrent.push(line);
      runs.push({
        experiment: recordExperiment,
        runId: null,
        runName: null,
        repository: null,
        readings: [],
        reason,
        version: null,
      });
      lines.push(line);
      counted.push(
        unknownCounts(`the record that holds the grader's counts is unknown: ${reason}`)
      );
      continue;
    }
    if (status.observedAt !== null)
      observedAt =
        observedAt === null ? status.observedAt : Math.min(observedAt, status.observedAt);
    const ofRun = {
      runId: run?.runId ?? null,
      runName: run?.runName ?? null,
      repository: run?.repository ?? null,
    };
    const readAt = status.observedAt;
    const answered = status.answerReason;
    const kept: RunRecord =
      run != null && status.observedAt !== null && answered === null
        ? {
            experiment: recordExperiment,
            state: "read",
            runId: ofRun.runId ?? "",
            runName: ofRun.runName ?? "",
            repository: ofRun.repository,
            readings: storedReadings(readingsOf.all(experiment, from, to, from - gradeBaselineMs)),
          }
        : {
            experiment: recordExperiment,
            state: "unknown",
            ...ofRun,
            reason: answered ?? status.reason ?? neverRead,
            failure: answered === null ? "read" : "answer",
          };
    const shown = recordInWindow(kept, from, to);
    if (shown.version !== null && (version === null || shown.version > version))
      version = shown.version;
    const pastRead = readAt !== null && to > readAt;
    if (pastRead) notCurrent.push(`${recordExperiment}'s record was last read at ${iso(readAt)}`);
    counted.push(
      kept.state === "read"
        ? graderCountsOf(kept.readings, from, to, pastRead ? readAt : null, listed)
        : unknownCounts(`the record that holds the grader's counts is unknown: ${kept.reason}`)
    );
    // Past the read, the run's reason under its own heading says "its record". Its line in the
    // whole record's reason says "the record" where the answer it wraps names the experiment, so
    // that line names it once. A run with readings has no line, but past the read its reason says
    // that the window after the read is not read yet, so its readings do not read as complete.
    const named = shown.reason !== null && answerNamesExperiment(shown.reason, recordExperiment);
    let reason = shown.reason;
    let line = reason === null || named ? reason : `${recordExperiment}: ${reason}`;
    if (shown.reason !== null && pastRead) {
      if (from >= readAt && kept.state === "read") {
        reason = `its record was last read at ${iso(readAt)}, at or before the window's start, so the window is not read yet`;
        line = `${recordExperiment}: ${reason}`;
      } else {
        const asOf = (whose: string) =>
          `as of the last read of ${whose} record, at ${iso(readAt)}: ${shown.reason}`;
        reason = asOf("its");
        line = named ? asOf("the") : `${recordExperiment}: ${reason}`;
      }
    } else if (pastRead) {
      reason = `its record was last read at ${iso(readAt)}, so the window after that read is not read yet`;
    }
    runs.push({
      experiment: recordExperiment,
      ...ofRun,
      readings: shown.readings.map((reading) => ({
        at: iso(reading.at),
        step: reading.step,
        values: shownValues(reading.values),
      })),
      reason,
      version: shown.version === null ? null : iso(shown.version),
    });
    if (line !== null) lines.push(line);
  }
  return {
    record: {
      metrics: [...recordMetrics],
      runs,
      // A run has a line exactly when the window shows no reading of it, for whatever cause. So
      // the whole record has a reason only when no run has a reading: the one run's own reason, or
      // the distinct lines of several runs.
      reason:
        lines.length < runs.length || runs.length === 0
          ? null
          : runs.length === 1
            ? (runs[0]?.reason ?? null)
            : [...new Set(lines)].join("; "),
    },
    source: {
      observedAt: observedAt === null ? null : iso(observedAt),
      version: version === null ? null : iso(version),
      reason: notCurrent.length === 0 ? null : [...new Set(notCurrent)].join("; "),
    },
    proofs:
      counted.length === 1 && counted[0] !== undefined
        ? counted[0]
        : unknownCounts(
            counted.length === 0
              ? "no experiment is selected, so no record holds the grader's counts"
              : `the selected experiments (${[...chosen.values()].map(({ recordExperiment }) => recordExperiment).join(", ")}) do not share one record, and the tool adds no grader counts across experiments`
          ),
  };
}

/** The stored rows of one run as readings, each with the values recorded at its time and step. */
function storedReadings(
  rows: ReadonlyArray<{ at: number; step: number; metric: string; value: number }>
) {
  const readings = new Map<string, Reading>();
  for (const row of rows) {
    if (!stored.has(row.metric)) continue;
    const slot = `${row.at}/${row.step}`;
    const reading = readings.get(slot) ?? { at: row.at, step: row.step, values: {} };
    reading.values[row.metric as StoredMetric] = row.value;
    readings.set(slot, reading);
  }
  return [...readings.values()];
}

type Kind = keyof Experiment["proofs"];
/** One push's reading: the recorder writes every value of a push at the push's time and step. */
type Reading = { at: number; step: number; values: StoredValues };

/** What each grader count is, as its reasons name it. */
const countWords: Record<Kind, string> = {
  points: "point theorem count",
  functions: "proved function count",
};

/** The keys each count reads at a reading, in the order a reason names the first one missing. */
const countKeys: Record<Kind, readonly StoredMetric[]> = {
  points: ["checked.points"],
  functions: ["functions.judged", "functions.proved", "functions.linked", "functions.unmeasured"],
};

const whole = (value: number | undefined) =>
  value !== undefined && Number.isInteger(value) && value >= 0 ? value : null;

/**
 * The grader's value of `kind` at one reading, or null where the reading does not hold it: for
 * `points`, `checked.points`; for `functions`, `functions.proved` plus `functions.linked` at a
 * reading whose `functions.judged` is 1, the functions the grader proved, linked or not. The
 * recorder writes every level beside `functions.judged`, so a judged reading that lacks
 * `functions.unmeasured`, which the count shows beside it, holds no verdicts the tool can show.
 * Where `heedsMark`, a reading that holds the recorder's `ci.not_graded` mark gives no value, also
 * beside counts (`pushMarks`).
 */
function gradedValue(kind: Kind, values: StoredValues, heedsMark: boolean): number | null {
  if (heedsMark && values["ci.not_graded"] !== undefined) return null;
  if (kind === "points") return whole(values["checked.points"]);
  if (values["functions.judged"] !== 1 || whole(values["functions.unmeasured"]) === null)
    return null;
  const proved = whole(values["functions.proved"]);
  const linked = whole(values["functions.linked"]);
  return proved === null || linked === null ? null : proved + linked;
}

/**
 * Why a reading gives no value of `kind` (`gradedValue`): the recorder's not-graded mark, the
 * first key it lacks, a `functions.judged` other than 1, or a value that is not a whole number of
 * 0 or more.
 */
function notHeld(kind: Kind, values: StoredValues, heedsMark: boolean): string {
  if (heedsMark && values["ci.not_graded"] !== undefined)
    return "holds ci.not_graded, the recorder's mark of a push that CI did not grade, of the zero that a submission's fault scores, or of pushes at one time whose order it could not prove";
  for (const key of countKeys[kind]) {
    const value = values[key];
    if (value === undefined) return `does not hold ${key}`;
    if (key === "functions.judged" && value !== 1)
      return `holds functions.judged ${value}, not 1, so the grader judged no function there`;
    if (whole(value) === null)
      return `holds ${key} ${value}, which is not a whole number of 0 or more`;
  }
  return `does not hold the ${countWords[kind]}`;
}

function unknownCount(reason: string): GraderCount {
  return {
    start: null,
    end: null,
    added: null,
    from: null,
    through: null,
    coversWindow: null,
    total: null,
    reason,
  };
}

function unknownCounts(reason: string): Experiment["proofs"] {
  return {
    points: unknownCount(reason),
    functions: { ...unknownCount(reason), linked: null, unmeasured: null },
  };
}

/** The first 12 hex digits of a commit as the number the recorder writes (`sample.revision12`). */
function revisionOf(commit: string | null): number | null {
  return commit !== null && /^[0-9a-f]{12}/i.test(commit)
    ? Number.parseInt(commit.slice(0, 12), 16)
    : null;
}

/** The pushes one count runs between, before any value is read, and why one is not known. */
interface Endpoints {
  first: Reading | undefined;
  newest: Reading | undefined;
  /** True when `first` is the newest push of the seven days before the window. */
  standing: boolean;
  /** Why the window's newest push is not known. */
  newestMissing: string | null;
  /** Why the push the change starts at is not known. */
  firstMissing: string | null;
  /** Why the pushes are not the ones the CI grades list, where they are not. */
  unchecked: string | null;
  /** How a reason names the reading at each endpoint. */
  firstWords: string;
  newestWords: string;
}

/**
 * The endpoint pushes of a count over `[from, to)`. With the CI grade listing's pushes (`listed`),
 * they are those same pushes, each found in the record by its revision (`sample.revision12`) and
 * the time it was pushed, so a commit pushed twice is two pushes. A listed push whose grade does
 * not stand (`ListedPush.grade`: its grade failed, CI is still grading it, or its grading saved no
 * result), or that the record holds no reading of, leaves the change unknown, and no other reading
 * stands in for it; the listing's caveat says what a known count may miss. Without the listing,
 * the record's own readings give them (the newest reading of the seven days before the window, or
 * else the window's oldest reading), and `unchecked` says what the record alone cannot see.
 */
function endpointsOf(
  pushes: readonly Reading[],
  from: number,
  to: number,
  listed: GradePushes
): Endpoints {
  const before = pushes.filter(({ at }) => at >= from - gradeBaselineMs && at < from);
  const inWindow = pushes.filter(({ at }) => at >= from && at < to);
  if (typeof listed === "string") {
    const prior = before.at(-1);
    const newest = inWindow.at(-1);
    const first = prior ?? (inWindow.length > 1 ? inWindow[0] : undefined);
    return {
      first,
      newest,
      standing: prior !== undefined,
      newestMissing: newest === undefined ? "no reading of the record is in the window" : null,
      firstMissing:
        first === undefined
          ? "no reading of the record is in the seven days before the window, and the window holds fewer than two readings that could start the change, so the change over the window is not known"
          : null,
      unchecked: `the CI grades do not name the window's pushes (${listed}), so the count does not check for an endpoint push whose grade failed, one that CI is still grading, or one whose grading saved no result`,
      firstWords:
        prior !== undefined
          ? "the newest reading of the record in the seven days before the window"
          : "the window's oldest reading of the record",
      newestWords: "the window's newest reading of the record",
    };
  }
  const find = (push: ListedPush, among: readonly Reading[], words: string) => {
    const named = `${push.commit?.slice(0, 12) ?? "a push with no commit"} at ${push.at === null ? "an unknown time" : iso(push.at)}`;
    if (push.grade !== null)
      return {
        reading: undefined,
        missing: `the CI grades give ${words}, ${named}, no grade that stands (${push.grade}), so the record gives no count there, and no other reading stands in for it`,
      };
    const revision = revisionOf(push.commit);
    const reading =
      revision === null || push.at === null
        ? undefined
        : among
            .filter(({ at, values }) => values["sample.revision12"] === revision && at === push.at)
            .at(-1);
    return {
      reading,
      missing:
        reading === undefined
          ? `the record holds no reading of ${words} that the CI grades list, ${named}, and no other reading stands in for it`
          : null,
    };
  };
  const newest =
    listed.newest === null
      ? { reading: undefined, missing: "the CI grades list no push in the window" }
      : find(listed.newest, inWindow, "the window's newest push");
  const first =
    listed.prior !== null
      ? find(listed.prior, before, "the newest push in the seven days before the window")
      : listed.oldest !== null
        ? find(listed.oldest, inWindow, "the window's oldest graded push")
        : {
            reading: undefined,
            missing:
              "the CI grades list no push in the seven days before the window and fewer than two graded pushes in it, so the change over the window is not known",
          };
  // A reading of a push newer than the listing's newest is one the listing lacks: say so beside
  // the count, which ends at the listed push.
  const listedAt = listed.newest?.at ?? null;
  const unlisted =
    listedAt === null ? undefined : inWindow.filter(({ at }) => at > listedAt).at(-1);
  return {
    first: first.reading,
    newest: newest.reading,
    standing: listed.prior !== null,
    newestMissing: newest.missing,
    firstMissing: first.missing,
    unchecked:
      [
        listed.caveat,
        unlisted === undefined
          ? null
          : `the record holds a reading of a newer push, at ${iso(unlisted.at)}, than the CI grades list, so the count may miss it`,
      ]
        .filter((part) => part !== null)
        .join("; ") || null,
    firstWords:
      listed.prior !== null
        ? "the record's reading of the newest push in the seven days before the window"
        : "the record's reading of the window's oldest graded push",
    newestWords: "the record's reading of the window's newest push",
  };
}

/**
 * One grader count over `[from, to)` from one run's readings, between the pushes the CI grades
 * take (`endpointsOf`, `readMeasure` in graded.ts). Each reading is one push, whatever it holds.
 * `start` is at the newest push in the seven days before the window; only where those days hold
 * none does the window's oldest graded push start the change, and then only while the window holds
 * two or more. `end` is at the window's newest push. An endpoint push whose grade does not stand,
 * that does not hold the count, or that the record holds no reading of leaves `added` unknown with
 * the reason, and no other push stands in for it, so a push the grader did not count is never read
 * as no change. `readAt` is the record's last read where the window runs past it: the reason then
 * says that grades after that read are not in the count.
 */
function graderCountOf(
  kind: Kind,
  readings: readonly Reading[],
  from: number,
  to: number,
  readAt: number | null,
  listed: GradePushes
): { count: GraderCount; last: Reading | undefined } {
  const pushes = [...readings].sort((a, b) => a.at - b.at || a.step - b.step);
  const endpoints = endpointsOf(pushes, from, to, listed);
  const { first, newest, standing, unchecked } = endpoints;
  const what = countWords[kind];
  // Without the listing, the recorder's not-graded mark is the record's only sign that a push's
  // grade does not stand, so a marked reading gives no count, also beside counts. With the listing,
  // each endpoint's own grade decides (`endpointsOf`), and its revision names the push.
  const heedsMark = typeof listed === "string";
  const start = first === undefined ? null : gradedValue(kind, first.values, heedsMark);
  const end = newest === undefined ? null : gradedValue(kind, newest.values, heedsMark);
  const added = start === null || end === null ? null : end - start;
  const missing =
    newest === undefined
      ? (endpoints.newestMissing ?? "the window's newest push is not known")
      : end === null
        ? `${endpoints.newestWords}, at ${iso(newest.at)}, ${notHeld(kind, newest.values, heedsMark)}, so it gives no ${what}, and no older reading stands in for it`
        : first === undefined
          ? (endpoints.firstMissing ?? "the push that starts the change is not known")
          : start !== null
            ? null
            : `${endpoints.firstWords}, at ${iso(first.at)}, ${notHeld(kind, first.values, heedsMark)}, so it gives no ${what}, and no other reading stands in for it`;
  const last = end === null ? undefined : newest;
  const total = last?.values[kind === "points" ? "total.points" : "total.functions"];
  const lastRead =
    readAt === null
      ? null
      : missing === null
        ? `the record was last read at ${iso(readAt)}, so a grade after that read is not counted`
        : `the record was last read at ${iso(readAt)}`;
  const count: GraderCount = {
    start,
    end,
    added,
    from: start === null || first === undefined ? null : iso(first.at),
    through: last === undefined ? null : iso(last.at),
    coversWindow: added === null ? null : standing,
    total: whole(total),
    reason: [missing ?? unchecked, lastRead].filter((part) => part !== null).join("; ") || null,
  };
  return { count, last };
}

/**
 * Both grader counts of one run over `[from, to)` (`graderCountOf`) at the pushes the CI grade
 * listing names (`listed`), with `functions.linked` and `functions.unmeasured` of the reading that
 * ends a known function count beside it.
 */
export function graderCountsOf(
  readings: readonly Reading[],
  from: number,
  to: number,
  readAt: number | null,
  listed: GradePushes
): Experiment["proofs"] {
  const functions = graderCountOf("functions", readings, from, to, readAt, listed);
  const end = functions.last?.values;
  return {
    points: graderCountOf("points", readings, from, to, readAt, listed).count,
    functions: {
      ...functions.count,
      linked: whole(end?.["functions.linked"]),
      unmeasured: whole(end?.["functions.unmeasured"]),
    },
  };
}
