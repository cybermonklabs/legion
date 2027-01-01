import { type Model, openModel } from "../../model";
import {
  prepareSurfaces,
  realClock,
  type SurfaceClock,
  surfaceGenerationRead,
  writeSurfaces,
} from "../../model/surface-steps";
import {
  type MlflowReader,
  moreThanOneRun,
  noActiveRun,
  type RunRecord,
} from "../../sources/mlflow";
import { migrations } from "./index";
import { recordRefresh } from "./record";

export const span = {
  from: Date.parse("2033-05-02T00:00:00Z"),
  to: Date.parse("2033-05-03T00:00:00Z"),
};
export const firstRead = span.to + 300_000;
export const secondRead = span.to + 900_000;
export const wren = "linux-exp-wren-one";
export const heron = "linux-exp-heron-two";
export const oak = "oak-trial";
export const mixed = "peek-oak";
export const wrenRunId = "3f9c2d7a1b4e4f0c8d5a6b7c8d9e0f12";

/**
 * The launcher's evidence of an experiment's sessions, as the read model stores it: a repository
 * experiment `linux-exp-<id>` is named by its sessions' repository, any other by the launcher.
 */
export const evidenceOf = (experiment: string) =>
  experiment.startsWith("linux-exp-") ? '["experiment_repository"]' : '["experiment_path"]';

/** A read model whose members belong to `experiments`, one session each. */
export function model(
  experiments: readonly string[],
  evidence: (experiment: string) => string = evidenceOf
) {
  const opened = openModel(":memory:", migrations);
  for (const [index, experiment] of experiments.entries())
    opened.db.run(
      `INSERT INTO experiment_memberships
       VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, ?)`,
      [experiment, `s-${index}`, span.from, evidence(experiment)]
    );
  return Object.assign(opened, { [Symbol.dispose]: () => opened.close() });
}

export async function refresh(
  opened: Model,
  reader: MlflowReader,
  {
    observedAt = firstRead,
    budgetMs = 60_000,
    rowsPerWrite = undefined as number | undefined,
    members = "experiment_memberships" as Parameters<typeof surfaceGenerationRead>[1],
    beforeWrite = () => {},
    clock = realClock as SurfaceClock,
  } = {}
) {
  const prepared = await prepareSurfaces(
    opened.db,
    surfaceGenerationRead(opened.db, members),
    [recordRefresh(() => reader, { rowsPerWrite })],
    { ...span, observedAt, previous: null },
    new AbortController().signal,
    budgetMs,
    null,
    false,
    clock
  );
  beforeWrite();
  opened.db.transaction(() =>
    writeSurfaces(opened.db, prepared, "g", observedAt, budgetMs, null, clock)
  )();
  return prepared;
}

/**
 * A budget clock that moves only when nothing else can run: once every pending read waits, it
 * jumps to its next timeout and ends that wait. A budget then ends after each read that can finish
 * has finished, however slowly the machine runs them.
 */
export function idleClock(): SurfaceClock {
  let time = 0;
  const timers: { at: number; end: AbortController }[] = [];
  let waiting = false;
  const next = () => {
    timers.sort((a, b) => a.at - b.at);
    const due = timers.shift();
    if (!due) {
      waiting = false;
      return;
    }
    time = Math.max(time, due.at);
    due.end.abort(new DOMException("The budget ended.", "TimeoutError"));
    setImmediate(next);
  };
  return {
    now: () => time,
    timeout(ms) {
      const end = new AbortController();
      timers.push({ at: time + ms, end });
      if (!waiting) {
        waiting = true;
        setImmediate(next);
      }
      return end.signal;
    },
  };
}

export const rows = (opened: Model) => ({
  runs: opened.db.query("SELECT * FROM experiment_record_runs ORDER BY experiment").all(),
  readings: opened.db
    .query("SELECT * FROM experiment_record_readings ORDER BY experiment, at, step, metric")
    .all(),
  status: opened.db.query("SELECT * FROM experiment_record_status ORDER BY experiment").all(),
});

/** A reader that answers from `records` and keeps the experiments it was asked for. */
export function fakeReader(records: Record<string, RunRecord>) {
  const asked: string[] = [];
  const reader: MlflowReader = {
    async readRecord(experiment) {
      asked.push(experiment);
      const record = records[experiment];
      if (!record) throw new Error(`The test has no answer for ${experiment}.`);
      return record;
    },
  };
  return { asked, reader };
}

export const wrenRecord: Extract<RunRecord, { state: "read" }> = {
  experiment: "wren-one",
  state: "read",
  runId: wrenRunId,
  runName: "Wren one",
  repository: "fixture-birds/wren-lab",
  readings: [
    {
      at: Date.parse("2033-05-02T06:00:00Z"),
      step: 7,
      values: { "checked.points": 0, "total.points": 12 },
    },
    {
      at: Date.parse("2033-05-02T07:30:00Z"),
      step: 9,
      values: { "checked.built.proofs": 31 },
    },
  ],
};

/** MLflow's answer for an experiment with no active run. */
export const noRun = (experiment: string): Extract<RunRecord, { state: "unknown" }> => ({
  experiment,
  state: "unknown",
  runId: null,
  runName: null,
  repository: null,
  reason: noActiveRun(experiment, "fixture-exp"),
  failure: "answer",
});

/** MLflow's answer for an experiment with more than one run. */
export const twoRuns = (experiment: string): Extract<RunRecord, { state: "unknown" }> => ({
  ...noRun(experiment),
  reason: moreThanOneRun(experiment),
});

/** A read that failed after the search found one run, which it names. */
export const historyFailed = (
  run: Pick<RunRecord, "runId" | "runName" | "repository">
): RunRecord => ({
  experiment: "wren-one",
  state: "unknown",
  ...run,
  reason: "MLflow failed the read: HTTP 502",
  failure: "read",
});
