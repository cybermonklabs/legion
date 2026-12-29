import type { Database } from "bun:sqlite";
import { type RecordMetric, recordMetrics } from "../../../shared/experiment-record";
import {
  type Migration,
  type RefreshStep,
  surfacePreparation,
  type WriteGeneration,
} from "../../model";
import { iso } from "../../selection";
import {
  experimentOf,
  type MlflowReader,
  type RunRecord,
  recordInWindow,
} from "../../sources/mlflow";
import type { Experiment } from "./contract";
import { experimentIdOf } from "./merges";

/**
 * The model's copy of the record each experiment keeps of itself in MLflow, read whole for every
 * experiment of the read model that has one (`recordExperimentOf`). Times are Unix milliseconds.
 * The tool shows these values as they are recorded and computes nothing from them.
 *
 * `experiment_record_runs` holds the run of each such experiment: the read model's `experiment`,
 * the `record_experiment` the record is kept under, and the run's `run_id`, `run_name` and
 * `repository`, each null where MLflow names no single run. The repository is the run's own tag,
 * kept for audit: it selects no merge, no grade and nothing else.
 *
 * `experiment_record_readings` holds one row for each metric of each reading of that run: its
 * `at`, its `step` and the `value` as MLflow gives it. A metric with no point at a reading has no
 * row, which is not the same as a recorded 0.
 *
 * `experiment_record_status` holds `observed_at`, the time of the last good read, which the run
 * and its readings come from; `answer_reason`, why that read's record is unknown when MLflow's
 * own answer was the cause (an `answer` failure), null when it gave the readings; and the last
 * failure: `failed_at`, `reason` and `failure`. A `read` failure (no credential, a refusal, an
 * answer the reader cannot use, or a read the refresh's time ended) leaves the run, its readings,
 * `observed_at` and `answer_reason` as they are, so the last good record stays; it stores the run
 * it names only where no run is stored. An `answer` failure is a good read: it replaces the
 * record, the run keeps what the search found and the readings go.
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
        PRIMARY KEY (experiment)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

export const recordSurface = "experiment-record";
/**
 * Experiments read at the same time. One experiment's record takes eight requests, and each
 * refresh one or two more for its credential.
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
 * one place that chooses it. A launcher experiment keeps it under its own ID, as `experimentIdOf`
 * gives it. A repository experiment `linux-exp-<id>`, named before the launcher labelled its
 * sessions, keeps it under `<id>` (`experimentOf`). The tool reads no record of any other.
 */
export function recordExperimentOf(db: Database, experiment: string): RecordExperiment {
  const launched = experimentIdOf(db, experiment);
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
  /** The oldest read of their stored records, null when one of them has none. */
  lastRead: number | null;
}
type Result = (Asked & { answer: RunRecord }) | (Asked & { answer: null; reason: string });

async function readOne(
  reader: MlflowReader,
  asked: Asked,
  signals: { read: AbortSignal; refresh: AbortSignal; budget: AbortSignal }
): Promise<Result> {
  if (signals.budget.aborted) return { ...asked, answer: null, reason: budgetReason };
  try {
    return { ...asked, answer: await reader.readRecord(asked.record, signals.read) };
  } catch (error) {
    signals.refresh.throwIfAborted();
    if (signals.budget.aborted) return { ...asked, answer: null, reason: budgetReason };
    throw error;
  }
}

/**
 * One entry for each ID a record is kept under, in the order the refresh reads them: an ID that
 * a stored record does not hold yet first, then the ID whose stored record is oldest, and by ID
 * between equals. A refresh can end before it reads every record, and this order starts the next
 * where it ended, so each record is read in turn.
 */
function readQueue(db: Database): Asked[] {
  const lastRead = db.query<{ observedAt: number | null }, [string]>(
    "SELECT observed_at AS observedAt FROM experiment_record_status WHERE experiment = ?"
  );
  const byRecord = new Map<string, Asked>();
  for (const { id } of db
    .query<{ id: string }, []>("SELECT DISTINCT experiment_id AS id FROM experiment_memberships")
    .all()) {
    const { record } = recordExperimentOf(db, id);
    if (record === null) continue;
    const observedAt = lastRead.get(id)?.observedAt ?? null;
    const asked = byRecord.get(record);
    if (!asked) byRecord.set(record, { record, experiments: [id], lastRead: observedAt });
    else {
      asked.experiments.push(id);
      asked.lastRead =
        asked.lastRead === null || observedAt === null
          ? null
          : Math.min(asked.lastRead, observedAt);
    }
  }
  // A read time is a time after 1970, so -1 puts a record never read before every read one.
  return [...byRecord.values()].sort(
    (a, b) => (a.lastRead ?? -1) - (b.lastRead ?? -1) || (a.record < b.record ? -1 : 1)
  );
}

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
    `INSERT INTO experiment_record_status VALUES (?1, ?2, NULL, ?3, ?4, ?3)
     ON CONFLICT (experiment) DO UPDATE
       SET observed_at = ?2, failed_at = NULL, reason = ?3, failure = ?4, answer_reason = ?3`
  );
  const keepRecord = db.query(
    `INSERT INTO experiment_record_status VALUES (?1, NULL, ?2, ?3, 'read', NULL)
     ON CONFLICT (experiment) DO UPDATE SET failed_at = ?2, reason = ?3, failure = 'read'`
  );
  for (const result of results)
    for (const experiment of result.experiments) {
      const { answer } = result;
      if (answer === null) {
        keepRecord.run(experiment, observedAt, result.reason);
        continue;
      }
      if (answer.state === "unknown" && answer.failure === "read") {
        if (answer.runId !== null)
          nameRun.run(experiment, result.record, answer.runId, answer.runName, answer.repository);
        keepRecord.run(experiment, observedAt, answer.reason);
        continue;
      }
      putRun.run(experiment, result.record, answer.runId, answer.runName, answer.repository);
      dropReadings.run(experiment);
      if (answer.state === "read")
        for (const reading of answer.readings)
          for (const [metric, value] of Object.entries(reading.values))
            putReading.run(experiment, reading.at, reading.step, metric, value);
      putStatus.run(
        experiment,
        observedAt,
        answer.state === "read" ? null : answer.reason,
        answer.state === "read" ? null : "answer"
      );
    }
}

/** The reading rows that `writeRecords` writes for one result. */
function rowsOf(result: Result): number {
  if (result.answer?.state !== "read") return 0;
  let rows = 0;
  for (const reading of result.answer.readings) rows += Object.keys(reading.values).length;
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
    async prepare(cut, signal, { db, budgetEndsAt }): Promise<WriteGeneration> {
      const reader = readers();
      const experiments = readQueue(db);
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
              rows += rowsOf(result);
            }
          })
        );
      } finally {
        clearTimeout(timer);
      }
      return (writer) => {
        // The refresh's own observation time stamps the record, as it stamps the surface's state.
        writeRecords(writer, results, cut.observedAt ?? cut.to);
        return undefined;
      };
    },
  };
}

type ExperimentRecord = Experiment["record"];
type RecordRun = ExperimentRecord["runs"][number];
type ReadingValues = RecordRun["readings"][number]["values"];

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
}

const neverRead = "its record is not read yet";
const metrics: ReadonlySet<string> = new Set(recordMetrics);

/**
 * The stored record of each selected experiment over `[from, to)`, with the source that feeds it
 * and nothing else. A reading at `to` is outside the window. The readings are as stored: nothing
 * here adds, scales or compares them, and an experiment with no reading in the window reads
 * unknown with its reason, never 0. The source's reason holds each failed read of a selected
 * experiment and a failure of the record's whole refresh step.
 */
export function readExperimentRecord(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number
): { record: ExperimentRecord; source: Experiment["sources"]["record"] } {
  const runOf = db.query<RunRow, [string]>(
    `SELECT record_experiment AS recordExperiment, run_id AS runId, run_name AS runName, repository
     FROM experiment_record_runs WHERE experiment = ?`
  );
  const statusOf = db.query<StatusRow, [string]>(
    `SELECT observed_at AS observedAt, reason, failure, answer_reason AS answerReason
     FROM experiment_record_status WHERE experiment = ?`
  );
  const readingsOf = db.query<
    { at: number; step: number; metric: string; value: number },
    [string]
  >(
    `SELECT at, step, metric, value FROM experiment_record_readings
     WHERE experiment = ? ORDER BY at, step, metric`
  );
  const runs: RecordRun[] = [];
  const stepFailure = surfacePreparation(db, recordSurface)?.reason ?? null;
  const notCurrent: string[] = stepFailure === null ? [] : [stepFailure];
  let observedAt: number | null = null;
  let version: number | null = null;
  for (const experiment of experiments) {
    const status = statusOf.get(experiment);
    const run = runOf.get(experiment);
    const resolved = recordExperimentOf(db, experiment);
    if (!status) {
      const reason = resolved.reason ?? neverRead;
      notCurrent.push(reason);
      runs.push({
        experiment: resolved.record ?? experiment,
        runId: null,
        runName: null,
        repository: null,
        readings: [],
        reason,
        version: null,
      });
      continue;
    }
    if (status.failure === "read" && status.reason !== null) notCurrent.push(status.reason);
    if (status.observedAt !== null)
      observedAt =
        observedAt === null ? status.observedAt : Math.min(observedAt, status.observedAt);
    const named = {
      runId: run?.runId ?? null,
      runName: run?.runName ?? null,
      repository: run?.repository ?? null,
    };
    const recordExperiment = run?.recordExperiment ?? resolved.record ?? experiment;
    const answered = status.answerReason;
    const kept: RunRecord =
      run != null && status.observedAt !== null && answered === null
        ? {
            experiment: recordExperiment,
            state: "read",
            runId: named.runId ?? "",
            runName: named.runName ?? "",
            repository: named.repository,
            readings: storedReadings(readingsOf.all(experiment)),
          }
        : {
            experiment: recordExperiment,
            state: "unknown",
            ...named,
            reason: answered ?? status.reason ?? neverRead,
            failure: answered === null ? "read" : "answer",
          };
    const shown = recordInWindow(kept, from, to);
    if (shown.version !== null && (version === null || shown.version > version))
      version = shown.version;
    runs.push({
      experiment: recordExperiment,
      ...named,
      readings: shown.readings.map((reading) => ({
        at: iso(reading.at),
        step: reading.step,
        values: reading.values,
      })),
      reason: shown.reason,
      version: shown.version === null ? null : iso(shown.version),
    });
  }
  const unknown = runs.filter((run) => run.reason !== null);
  return {
    record: {
      metrics: [...recordMetrics],
      runs,
      // With every run unknown, each run's own reason is the whole record's: one run may be
      // not read yet while another holds no reading in the window.
      reason:
        unknown.length < runs.length || runs.length === 0
          ? null
          : runs.length === 1
            ? (runs[0]?.reason ?? null)
            : [...new Set(runs.map((run) => `${run.experiment}: ${run.reason}`))].join("; "),
    },
    source: {
      observedAt: observedAt === null ? null : iso(observedAt),
      version: version === null ? null : iso(version),
      reason: notCurrent.length === 0 ? null : [...new Set(notCurrent)].join("; "),
    },
  };
}

/** The stored rows of one run as readings, each with the values recorded at its time and step. */
function storedReadings(
  rows: ReadonlyArray<{ at: number; step: number; metric: string; value: number }>
) {
  const readings = new Map<string, { at: number; step: number; values: ReadingValues }>();
  for (const row of rows) {
    if (!metrics.has(row.metric)) continue;
    const slot = `${row.at}/${row.step}`;
    const reading = readings.get(slot) ?? { at: row.at, step: row.step, values: {} };
    reading.values[row.metric as RecordMetric] = row.value;
    readings.set(slot, reading);
  }
  return [...readings.values()];
}
