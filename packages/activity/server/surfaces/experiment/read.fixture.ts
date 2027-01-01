import { workTimeClassification } from "../../../shared/timeline";
import { proveMembership } from "../../membership-coverage.fixture";
import { type Model, openModel } from "../../model";
import { sessionSpans } from "../../model/session-spans";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { iso, withSelection } from "../../selection";
import { cutHostsSql, cutSessionsSql } from "../../sources/cut-guard";
import caseFile from "../../sources/mlflow-record-cases.json";
import type { StoreReader } from "../../sources/store";
import { type Experiment, experimentSchema } from "./contract";
import { migrations } from "./index";
import { mergeFactsSurface } from "./merges";
import { merge } from "./merges.fixture";
import { experimentMessageRefresh, messageHoursSql } from "./message-presence";
import { type ExperimentConfiguration, readExperiment } from "./read";
import { withExperimentSelection } from "./window";

export const hour = 3_600_000;
export const at = (isoTime: string) => Date.parse(isoTime);
export const fixtureProject = "FIXTURE";
const configured: ExperimentConfiguration = { project: fixtureProject };

export const day = { from: at("2026-12-26T00:00:00Z"), to: at("2026-12-27T00:00:00Z") };

/**
 * The record's eleven metrics, from the shared cases' expected record, not from this package's
 * code. The parse refuses a name the answer would refuse.
 */
export const caseMetrics = experimentSchema.shape.record.shape.metrics.parse(
  caseFile.cases[0]?.record.metrics
);

/**
 * An in-memory read model of one generation `g` over `span`, with four members of `forest-exp-a`
 * on two hosts and one of `exp-b`: their roles, spans, work coverage, uncounted work and
 * the hosts whose calls were read.
 */
export function experimentModel(span: { from: number; to: number } = day) {
  const model = openModel(":memory:", migrations);
  model.db.run(
    `UPDATE generation SET id = 'g', start_at = ?1, end_at = ?2, observed_at = ?2 + 300000,
      published_at = ?2 + 300000, session_spans_generation_id = 'g', work_sums_generation_id = 'g',
      uncounted_work_generation_id = 'g'`,
    [span.from, span.to]
  );
  const spans = sessionSpans(model.db, "g");
  for (const [experiment, host, session, role, evidence] of [
    ["forest-exp-a", "box-1", "measured", "prover", '["experiment_path"]'],
    ["forest-exp-a", "box-1", "no-coverage", "prover", '["experiment_path"]'],
    ["forest-exp-a", "box-2", "unmeasured", "prover", '["experiment_path"]'],
    ["forest-exp-a", "box-2", "uncounted", "reviewer", '["experiment_path"]'],
    ["exp-b", "box-3", "elsewhere", "prover", '["experiment_repository"]'],
  ] as const) {
    model.db.run("INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, ?, ?, NULL, ?)", [
      experiment,
      host,
      session,
      role,
      span.from,
      evidence,
    ]);
    model.db.run(`INSERT INTO ${spans} VALUES (?, ?, ?, ?)`, [host, session, span.from, span.to]);
  }
  model.db.run("INSERT INTO experiment_read_hosts VALUES ('box-1'), ('box-2'), ('box-3')");
  model.db.run(
    "INSERT INTO coverage VALUES ('experiment membership', NULL, NULL, 'unknown', NULL, NULL)"
  );
  model.db.run(
    `INSERT INTO coverage VALUES ('transcripts', 'box-1', ?1, 'complete', NULL, ?1),
      ('transcripts', 'box-2', ?1, 'complete', NULL, ?1)`,
    [span.to]
  );
  model.db.run(
    "INSERT INTO session_work_coverage VALUES ('box-1', 'measured', ?1), ('box-2', 'uncounted', ?1)",
    [span.to]
  );
  model.db.run(
    "INSERT INTO uncounted_work VALUES ('box-2', 'uncounted', 'recovery_unavailable'), ('box-2', 'unmeasured', 'recovery_unavailable')"
  );
  return Object.assign(model, { [Symbol.dispose]: () => model.close() });
}

/**
 * `experimentModel` whose membership records the store shows complete through the span's end
 * (`proveMembership`), for a test of the sums, counts and rankings that are null while they are
 * not. Production has no such proof yet.
 */
export function provedExperimentModel(span: { from: number; to: number } = day) {
  const model = experimentModel(span);
  proveMembership(model);
  return model;
}

export const prepared = (
  model: Model,
  surface: string,
  generation: string,
  observedAt: number,
  reason: string | null = null
) =>
  model.db.run("INSERT OR REPLACE INTO surface_preparations VALUES (?, ?, ?, NULL, NULL, ?)", [
    surface,
    generation,
    observedAt,
    reason,
  ]);

/**
 * Publishes the store's committed message hours through the Experiment refresh step. The cut
 * guard finds every host committed unless `guard` names a host with a load open at the cut
 * (`open`) or a session the store changed after it (`changed`); it refuses at once.
 */
export async function publishMessages(
  model: Model,
  messages: readonly { host: string; sessionId: string; at: number; committedAt: number }[] = [],
  guard: {
    open?: readonly string[];
    changed?: readonly { host: string; sessionId: string; reason: string }[];
  } = {}
) {
  const cut = { ...day, observedAt: day.to + 300_000, previous: null };
  const reader: StoreReader = async function* (sql, params, decode) {
    const hosts = params.hosts as string[];
    const sessions = params.sessions as string[];
    if (sql === cutHostsSql) {
      for (const host of hosts) {
        yield decode({ host, state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" });
        if (guard.open?.includes(host))
          yield decode({ host, state: "open", loads: 1, batch: 2, at: 2, block: 0, hash: "" });
      }
      return;
    }
    if (sql === cutSessionsSql({ messages: true })) {
      for (const row of guard.changed ?? [])
        if (hosts.some((host, i) => host === row.host && sessions[i] === row.sessionId))
          yield decode(row);
      return;
    }
    if (sql !== messageHoursSql) throw new Error("Expected the first read of message hours.");
    for (const message of messages)
      if (
        message.committedAt < Number(params.observedAt) &&
        message.at >= Number(params.from) &&
        hosts.some((host, i) => host === message.host && sessions[i] === message.sessionId)
      )
        yield decode({
          host: message.host,
          sessionId: message.sessionId,
          hour: String(Math.floor(message.at / hour) * hour),
        });
  };
  const budgetMs = 60_000;
  const steps = await prepareSurfaces(
    model.db,
    surfaceGenerationRead(model.db, "experiment_memberships"),
    [experimentMessageRefresh(reader, { openLoadWait: null })],
    cut,
    new AbortController().signal,
    budgetMs
  );
  model.db.transaction(() => writeSurfaces(model.db, steps, "g", cut.observedAt, budgetMs))();
}

const readSince = day.from - 24 * hour;
const repo = "acme/forest-exp-a";
const segment = JSON.stringify([4001, repo, "1", "proofs"]);

/** A consistent, covered merge facts read of `forest-exp-a` for the day, kept at `day.to + hour`. */
export function mergesRead(model: Model) {
  prepared(model, mergeFactsSurface(fixtureProject), "g", day.to + hour);
  model.db.run(
    `INSERT INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at, project)
     VALUES ('forest-exp-a', ?1, ?2, 1, 'a-launch-1', 'v1', ?2, ?3)`,
    [readSince, day.to + hour, fixtureProject]
  );
  model.db.run(
    `INSERT INTO experiment_merge_coverage
       (experiment_id, requested_since, segment, repository_id, repo, registration_version,
        measure, covered_from, covered_until, extended_at, state, reason)
     VALUES ('forest-exp-a', ?1, ?3, 4001, ?4, '1', 'proofs', ?1, ?2, NULL,
       'complete', NULL)`,
    [readSince, day.to + hour, segment, repo]
  );
}

/**
 * A record of an experiment, as the record refresh step stores it. `answerReason` is why the last
 * good read's record is unknown; it is `reason` by default when `failure` is "answer".
 */
export interface StoredRecord {
  experiment?: string;
  recordExperiment?: string;
  runId?: string | null;
  runName?: string | null;
  repository?: string | null;
  readings?: ReadonlyArray<{ at: number; step: number; values: Record<string, number> }>;
  observedAt?: number | null;
  failedAt?: number | null;
  reason?: string | null;
  failure?: "read" | "answer" | null;
  answerReason?: string | null;
  /** The ID a `read` failure asked for; `recordExperiment` by default. */
  failedRecord?: string | null;
}

/** Stores a record of `forest-exp-a`, read at `day.to + hour`, with the given parts replaced. */
export function recordStored(model: Model, record: StoredRecord = {}) {
  const {
    experiment = "forest-exp-a",
    recordExperiment = "a-run",
    runId = "5e0b7c3d9a1f42d8b6c0e7a9d3f15b84",
    runName = "A run",
    repository = "fixture-orchard/pear-lab",
    readings = [],
    observedAt = day.to + hour,
    failedAt = null,
    reason = null,
    failure = null,
    answerReason = failure === "answer" ? reason : null,
    failedRecord = failure === "read" ? recordExperiment : null,
  } = record;
  model.db.run("INSERT OR REPLACE INTO experiment_record_runs VALUES (?, ?, ?, ?, ?)", [
    experiment,
    recordExperiment,
    runId,
    runName,
    repository,
  ]);
  for (const reading of readings)
    for (const [metric, value] of Object.entries(reading.values))
      model.db.run("INSERT INTO experiment_record_readings VALUES (?, ?, ?, ?, ?)", [
        experiment,
        reading.at,
        reading.step,
        metric,
        value,
      ]);
  model.db.run(
    `INSERT OR REPLACE INTO experiment_record_status
       (experiment, observed_at, failed_at, reason, failure, answer_reason, failed_record)
     VALUES (?, ?, ?, ?, ?, ?, ?)`,
    [experiment, observedAt, failedAt, reason, failure, answerReason, failedRecord]
  );
}

/** A merged pull request of `forest-exp-a`, in the merge facts read `mergesRead` keeps. */
export function pullMerged(model: Model, number: number, mergedAt: number) {
  merge(model.db, number, mergedAt, {
    experiment: "forest-exp-a",
    since: readSince,
    factRepo: repo,
  });
}

/** The Experiment item read of `ids` over `window`, through the selection as the route reads it. */
export const read = (
  model: Model,
  window: { from: number; to: number } = day,
  ids: string[] = ["forest-exp-a"]
) =>
  withSelection(
    model,
    {
      scope: { kind: "experiments", ids },
      window: { from: iso(window.from), to: iso(window.to) },
    },
    (selected) => readExperiment(model.db, selected, configured)
  );

/**
 * The Experiment item read of `project`'s label over the day, through the selection as the route
 * reads it, configured for another project, so the label's own project must be the one asked.
 */
export const readLabel = (model: Model, label: string, project = "ACME") =>
  withSelection(
    model,
    {
      scope: { kind: "label", project, label },
      window: { from: iso(day.from), to: iso(day.to) },
    },
    (selected) => readExperiment(model.db, selected, configured)
  );

/**
 * The Experiment item read of `ids` over an exact window, as the route reads it: the stored rows
 * come from the millisecond envelope of `window`, and the read keeps the window's exact bounds.
 */
export const readExact = (
  model: Model,
  window: { from: string; to: string },
  ids: string[] = ["forest-exp-a"]
) =>
  withExperimentSelection(model, { scope: { kind: "experiments", ids }, window }, (selected) =>
    readExperiment(model.db, selected, configured)
  );

export const costHour = (
  model: Model,
  [host, session]: readonly [string, string],
  start: number,
  usd: number,
  unpriced = 0
) =>
  model.db.run("INSERT INTO experiment_cost_hours VALUES (?, ?, ?, ?, ?)", [
    host,
    session,
    start,
    usd,
    unpriced,
  ]);
export const toolHour = (model: Model, [host, session]: readonly [string, string], start: number) =>
  model.db.run(
    `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls)
     VALUES (?, ?, ?, 'bash', 1000, 1)`,
    [host, session, start]
  );
/**
 * Ties `session` on `host`, open all day, to an issue of the configured project, so it is one of
 * the sessions outside the experiment on a host the experiment uses.
 */
export function tieOutside(model: Model, [host, session]: readonly [string, string]) {
  const issue = `${fixtureProject}-9`;
  model.db.run("INSERT OR IGNORE INTO issues VALUES (?, ?, 'Helper work', 'todo')", [
    issue,
    fixtureProject,
  ]);
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES (?, ?, ?, NULL, 'helper', ?, NULL, '["title"]')`,
    [issue, host, session, day.from]
  );
  model.db.run(`INSERT INTO ${sessionSpans(model.db, "g")} VALUES (?, ?, ?, ?)`, [
    host,
    session,
    day.from,
    day.to,
  ]);
}
export const workHour = (
  model: Model,
  [host, session]: readonly [string, string],
  start: number,
  ms = hour
) =>
  model.db.run("INSERT INTO work_hours VALUES (?, ?, ?, 'model', ?, ?, 0, NULL)", [
    host,
    session,
    start,
    workTimeClassification.classifierVersion,
    ms,
  ]);
/**
 * Certifies the member's work through `through`. A member with neither a certification nor a census
 * row may hold work no read took, so a test that sums a member's work certifies it.
 */
export const certify = (
  model: Model,
  [host, session]: readonly [string, string],
  through: number
) =>
  model.db.run("INSERT OR REPLACE INTO session_work_coverage VALUES (?, ?, ?)", [
    host,
    session,
    through,
  ]);
export const measured = ["box-1", "measured"] as const;
export const noCoverage = ["box-1", "no-coverage"] as const;
export const unmeasured = ["box-2", "unmeasured"] as const;
export const uncounted = ["box-2", "uncounted"] as const;
export const roleOf = (experiment: Experiment, role: string) =>
  experiment.roles.find((entry) => entry.role === role);
export const sessionOf = (experiment: Experiment, sessionId: string) =>
  experiment.roles.flatMap((role) => role.top).find((session) => session.sessionId === sessionId);
export const reasonKind = (reason: string | null | undefined) =>
  reason === undefined ? "absent" : reason === null ? null : typeof reason;

export const standalone = (n: number) => new RegExp(`(?<![\\w.,:-])${n}(?![\\w.,:-])`);
