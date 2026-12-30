import { expect, test } from "bun:test";
import { type Model, openModel } from "../../model";
import {
  prepareSurfaces,
  surfaceGenerationRead,
  surfacePreparation,
  writeSurfaces,
} from "../../model/surface-steps";
import { iso } from "../../selection";
import {
  createMlflowReader,
  createMlflowReaders,
  type MlflowReader,
  type RunRecord,
} from "../../sources/mlflow";
import { migrations } from "./index";
import { experimentIdOf } from "./merges";
import { readExperimentRecord, recordRefresh, recordSurface } from "./record";

const span = { from: Date.parse("2033-05-02T00:00:00Z"), to: Date.parse("2033-05-03T00:00:00Z") };
const firstRead = span.to + 300_000;
const secondRead = span.to + 900_000;
const wren = "linux-exp-wren-one";
const heron = "linux-exp-heron-two";
const oak = "oak-trial";
const mixed = "peek-oak";
const wrenRunId = "3f9c2d7a1b4e4f0c8d5a6b7c8d9e0f12";

/**
 * The launcher's evidence of an experiment's sessions, as the read model stores it: a repository
 * experiment `linux-exp-<id>` is named by its sessions' repository, any other by the launcher.
 */
const evidenceOf = (experiment: string) =>
  experiment.startsWith("linux-exp-") ? '["experiment_repository"]' : '["experiment_path"]';

/** A read model whose members belong to `experiments`, one session each. */
function model(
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

async function refresh(
  opened: Model,
  reader: MlflowReader,
  {
    observedAt = firstRead,
    budgetMs = 60_000,
    rowsPerWrite = undefined as number | undefined,
    members = "experiment_memberships" as Parameters<typeof surfaceGenerationRead>[1],
    beforeWrite = () => {},
  } = {}
) {
  const prepared = await prepareSurfaces(
    opened.db,
    surfaceGenerationRead(opened.db, members),
    [recordRefresh(() => reader, { rowsPerWrite })],
    { ...span, observedAt, previous: null },
    new AbortController().signal,
    budgetMs
  );
  beforeWrite();
  opened.db.transaction(() => writeSurfaces(opened.db, prepared, "g", observedAt, budgetMs))();
  return prepared;
}

const rows = (opened: Model) => ({
  runs: opened.db.query("SELECT * FROM experiment_record_runs ORDER BY experiment").all(),
  readings: opened.db
    .query("SELECT * FROM experiment_record_readings ORDER BY experiment, at, step, metric")
    .all(),
  status: opened.db.query("SELECT * FROM experiment_record_status ORDER BY experiment").all(),
});

/** A reader that answers from `records` and keeps the experiments it was asked for. */
function fakeReader(records: Record<string, RunRecord>) {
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

const wrenRecord: RunRecord = {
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
const noRun = (experiment: string): Extract<RunRecord, { state: "unknown" }> => ({
  experiment,
  state: "unknown",
  runId: null,
  runName: null,
  repository: null,
  reason: `MLflow holds no active run for experiment ${experiment}`,
  failure: "answer",
});

test("stores the run, each reading and the read's time of an experiment it reads", async () => {
  using opened = model([wren]);
  const { asked, reader } = fakeReader({ "wren-one": wrenRecord });

  await refresh(opened, reader);

  expect(asked).toEqual(["wren-one"]);
  expect(rows(opened)).toEqual({
    runs: [
      {
        experiment: wren,
        record_experiment: "wren-one",
        run_id: wrenRunId,
        run_name: "Wren one",
        repository: "fixture-birds/wren-lab",
      },
    ],
    readings: [
      {
        experiment: wren,
        at: Date.parse("2033-05-02T06:00:00Z"),
        step: 7,
        metric: "checked.points",
        value: 0,
      },
      {
        experiment: wren,
        at: Date.parse("2033-05-02T06:00:00Z"),
        step: 7,
        metric: "total.points",
        value: 12,
      },
      {
        experiment: wren,
        at: Date.parse("2033-05-02T07:30:00Z"),
        step: 9,
        metric: "checked.built.proofs",
        value: 31,
      },
    ],
    status: [
      {
        experiment: wren,
        observed_at: firstRead,
        failed_at: null,
        reason: null,
        failure: null,
        answer_reason: null,
      },
    ],
  });
});

test("reads a launcher experiment under its own ID, a linux-exp- experiment under the ID after the prefix, and no other", async () => {
  // Every session of the launcher's experiment carries its label; this one's do not.
  using opened = model([oak, wren, mixed], (experiment) =>
    experiment === mixed ? '["experiment_path", "experiment_repository"]' : evidenceOf(experiment)
  );
  const oakRunId = "7d1e0c9b8a2f4e6d5c3b1a0f9e8d7c6b";
  const { asked, reader } = fakeReader({
    [oak]: { ...wrenRecord, experiment: oak, runId: oakRunId, runName: "Oak trial" },
    "wren-one": wrenRecord,
  });

  await refresh(opened, reader);

  expect(asked.toSorted()).toEqual([oak, "wren-one"]);
  expect(rows(opened).runs).toEqual([
    expect.objectContaining({ experiment: wren, record_experiment: "wren-one", run_id: wrenRunId }),
    expect.objectContaining({ experiment: oak, record_experiment: oak, run_id: oakRunId }),
  ]);
  const { runs } = readExperimentRecord(opened.db, [oak, mixed], span.from, span.to).record;
  expect(runs.map(({ experiment, runId }) => [experiment, runId])).toEqual([
    [oak, oakRunId],
    [mixed, null],
  ]);
  // The reason says why the tool does not ask, and claims nothing of what MLflow holds.
  expect(runs[1]?.reason).toEqual(expect.stringMatching(/launcher.*linux-exp-/));
  expect(runs[1]?.reason).not.toMatch(/MLflow/);
});

test("an experiment not read yet says so, and nothing that claims it has no record", () => {
  using opened = model([oak, wren]);

  const { record, source } = readExperimentRecord(opened.db, [oak, wren], span.from, span.to);

  expect(record.runs.map(({ experiment }) => experiment)).toEqual([oak, "wren-one"]);
  for (const reason of [...record.runs.map((run) => run.reason), source.reason, record.reason]) {
    expect(reason).toEqual(expect.stringMatching(/not read yet/));
    expect(reason).not.toMatch(/no (active )?(run|record)|holds no|not an experiment/i);
  }
});

test("a selection whose every run is unknown gives each run's own reason for the whole record", async () => {
  using opened = model([oak, wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord, [oak]: noRun(oak) }).reader);
  opened.db.run("DELETE FROM experiment_record_status WHERE experiment = ?", [oak]);
  opened.db.run("DELETE FROM experiment_record_runs WHERE experiment = ?", [oak]);
  const afterReadings = Date.parse("2033-05-02T07:31:00Z");

  const { record } = readExperimentRecord(
    opened.db,
    [oak, wren],
    afterReadings,
    afterReadings + 3_600_000
  );
  const reasons = record.runs.map((run) => run.reason);

  expect(reasons).toEqual([expect.stringMatching(/not read yet/), expect.any(String)]);
  expect(new Set(reasons).size).toBe(2);
  for (const run of record.runs)
    expect(record.reason).toContain(`${run.experiment}: ${run.reason}`);
});

test("beside a record that is read, the notice names the experiment whose record is not read", async () => {
  using opened = model([oak, wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord, [oak]: noRun(oak) }).reader);
  opened.db.run("DELETE FROM experiment_record_status WHERE experiment = ?", [oak]);
  opened.db.run("DELETE FROM experiment_record_runs WHERE experiment = ?", [oak]);

  const { record, source } = readExperimentRecord(opened.db, [oak, wren], span.from, span.to);
  const notRead = record.runs.find((run) => run.experiment === oak);

  expect(record.reason).toBeNull();
  expect(notRead?.reason).toMatch(/not read yet/);
  expect(source.reason).toBe(`${oak}: ${notRead?.reason}`);
});

test("a window that ends after the last read says what that read found and when, never more", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const readAt = new Date(firstRead).toISOString();
  const afterReadings = Date.parse("2033-05-02T07:31:00Z");
  const before = readExperimentRecord(opened.db, [wren], afterReadings, span.to);
  const atRead = readExperimentRecord(opened.db, [wren], afterReadings, firstRead);

  const across = readExperimentRecord(opened.db, [wren], afterReadings, firstRead + 3_600_000);
  const after = readExperimentRecord(opened.db, [wren], firstRead, firstRead + 3_600_000);
  const shown = readExperimentRecord(opened.db, [wren], span.from, firstRead + 3_600_000);

  // Inside the read, the reason is the read's own finding, and the source has no note.
  expect(before.record.runs[0]?.reason).not.toContain(readAt);
  expect(before.source.reason).toBeNull();
  // A window that ends at the read is inside it.
  expect(atRead.record.runs[0]?.reason).not.toContain(readAt);
  expect(atRead.source.reason).toBeNull();
  // Past the read, each reason and the source name the read's time; the readings stay as read.
  expect(across.record.runs[0]?.reason).toContain(readAt);
  expect(across.record.runs[0]?.reason).toContain(before.record.runs[0]?.reason ?? "no reason");
  expect(after.record.runs[0]?.reason).toEqual(
    expect.stringMatching(new RegExp(`${readAt}.*not read yet`))
  );
  expect(after.record.runs[0]?.reason).toContain("at or before the window's start");
  expect(shown.record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
  for (const { record, source } of [across, after, shown]) {
    expect(source.reason).toContain(readAt);
    expect(record.reason ?? source.reason).toContain(readAt);
  }
});

test("a window that starts at or after the last read keeps MLflow's answer when that was the cause", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": noRun("wren-one") }).reader);
  const readAt = new Date(firstRead).toISOString();

  for (const from of [firstRead, firstRead + 60_000]) {
    const { record } = readExperimentRecord(opened.db, [wren], from, from + 3_600_000);

    expect(record.runs[0]?.reason).toContain(readAt);
    expect(record.runs[0]?.reason).toContain(noRun("wren-one").reason);
  }
});

test("reads an ID once when two experiments of the read model take it, and stores the record for both", async () => {
  using opened = model(["wren-one", wren]);
  const { asked, reader } = fakeReader({ "wren-one": wrenRecord });

  await refresh(opened, reader);

  expect(asked).toEqual(["wren-one"]);
  const { runs, readings, status } = rows(opened);
  expect(runs).toEqual(
    [wren, "wren-one"].map((experiment) => ({
      experiment,
      record_experiment: "wren-one",
      run_id: wrenRunId,
      run_name: "Wren one",
      repository: "fixture-birds/wren-lab",
    }))
  );
  expect(readings).toHaveLength(6);
  expect(status).toEqual([
    expect.objectContaining({ experiment: wren, observed_at: firstRead }),
    expect.objectContaining({ experiment: "wren-one", observed_at: firstRead }),
  ]);
});

test("two selected experiments that keep one record show it once, in either order", async () => {
  using opened = model(["wren-one", wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record } = readExperimentRecord(opened.db, selected, span.from, span.to);

    expect(record.runs.map((run) => run.experiment)).toEqual(["wren-one"]);
    expect(record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
  }
});

test("one record shows from the experiment with the newest stored read, whichever is listed first", async () => {
  for (const change of ["member new since the read", "older read"] as const) {
    using opened = model(["wren-one", wren]);
    await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
    if (change === "member new since the read")
      for (const table of ["experiment_record_status", "experiment_record_runs"])
        opened.db.run(`DELETE FROM ${table} WHERE experiment = 'wren-one'`);
    else
      opened.db.run("UPDATE experiment_record_status SET observed_at = ? WHERE experiment = ?", [
        secondRead,
        wren,
      ]);
    // The entry not chosen holds no reading, so only the chosen one can show them.
    opened.db.run("DELETE FROM experiment_record_readings WHERE experiment = 'wren-one'");

    for (const selected of [
      ["wren-one", wren],
      [wren, "wren-one"],
    ]) {
      const { record, source } = readExperimentRecord(opened.db, selected, span.from, span.to);

      expect(record.runs).toEqual([
        expect.objectContaining({ experiment: "wren-one", reason: null }),
      ]);
      expect(record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
      expect(source.reason).toBeNull();
    }
  }
});

test("an experiment that keeps no record shows apart from one whose record is stored, in either order", async () => {
  using opened = model(["wren-one", wren], (experiment) =>
    experiment === "wren-one"
      ? '["experiment_path", "experiment_repository"]'
      : evidenceOf(experiment)
  );
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record } = readExperimentRecord(opened.db, selected, span.from, span.to);

    expect(record.runs).toHaveLength(2);
    expect(record.runs.find((run) => run.runId === wrenRunId)?.readings).toHaveLength(
      wrenRecord.readings.length
    );
    expect(record.runs.find((run) => run.runId === null)?.reason).toMatch(/no launcher label/);
  }
});

test("an experiment whose only read failed shows a shared record's failure, not that it is not read, in either order", () => {
  using opened = model(["wren-one", wren]);
  const failed = "MLflow failed the read: HTTP 502";
  opened.db.run("INSERT INTO experiment_record_status VALUES (?, NULL, ?, ?, 'read', NULL)", [
    wren,
    firstRead,
    failed,
  ]);

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record } = readExperimentRecord(opened.db, selected, span.from, span.to);

    expect(record.runs).toEqual([
      expect.objectContaining({ experiment: "wren-one", reason: failed }),
    ]);
  }
});

test("a failed read is noted beside a shared record also when another experiment's entry shows it", async () => {
  using opened = model(["wren-one", wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const failed = "MLflow failed the read: HTTP 502";
  opened.db.run(
    `UPDATE experiment_record_status
     SET observed_at = NULL, failed_at = ?, reason = ?, failure = 'read' WHERE experiment = 'wren-one'`,
    [secondRead, failed]
  );

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record, source } = readExperimentRecord(opened.db, selected, span.from, span.to);

    expect(record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
    expect(source.reason).toBe(`wren-one: ${failed}`);
  }
});

test("a failed read is named by the record ID it tried, not by the ID of the record it keeps", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const failed = "MLflow failed the read: HTTP 502";
  // The last good read kept the record under an older ID; the failed read tried the current one.
  opened.db.run("UPDATE experiment_record_runs SET record_experiment = 'wren-old'");
  opened.db.run("UPDATE experiment_record_status SET failed_at = ?, reason = ?, failure = 'read'", [
    secondRead,
    failed,
  ]);

  const { record, source } = readExperimentRecord(opened.db, [wren], span.from, span.to);

  expect(record.runs.map((run) => run.experiment)).toEqual(["wren-old"]);
  expect(source.reason).toBe(`wren-one: ${failed}`);
});

test("the notice names an experiment that keeps no record once, in its own reason", () => {
  using opened = model([mixed], () => '["experiment_path", "experiment_repository"]');

  const { record, source } = readExperimentRecord(opened.db, [mixed], span.from, span.to);

  expect(record.runs[0]?.reason).toMatch(new RegExp(`^${mixed} has no launcher label`));
  expect(source.reason).toBe(record.runs[0]?.reason ?? "no run reason");
});

test("the next refresh drops the stored record of an experiment that left the read model", async () => {
  using opened = model([wren, heron]);
  const records = {
    "wren-one": wrenRecord,
    "heron-two": { ...wrenRecord, experiment: "heron-two" },
  };
  await refresh(opened, fakeReader(records).reader);
  const tables = [
    "experiment_record_runs",
    "experiment_record_readings",
    "experiment_record_status",
  ];
  const stored = () =>
    tables.map(
      (table) =>
        opened.db
          .query<{ rows: number }, [string]>(
            `SELECT count(*) AS rows FROM ${table} WHERE experiment = ?`
          )
          .get(heron)?.rows
    );
  const before = stored();
  opened.db.run("DELETE FROM experiment_memberships WHERE experiment_id = ?", [heron]);

  await refresh(opened, fakeReader(records).reader, { observedAt: secondRead });

  expect(before.every((rows) => (rows ?? 0) > 0)).toBe(true);
  expect(stored()).toEqual([0, 0, 0]);
  expect(rows(opened).status).toEqual([expect.objectContaining({ experiment: wren })]);
});

test("drops the stored record of an experiment that leaves the read model while the refresh reads it", async () => {
  using opened = model([wren, heron]);
  const records = {
    "wren-one": wrenRecord,
    "heron-two": { ...wrenRecord, experiment: "heron-two" },
  };
  const { asked, reader } = fakeReader(records);

  // The refresh reads both; the generation it publishes before the write no longer holds heron.
  await refresh(opened, reader, {
    beforeWrite: () =>
      opened.db.run("DELETE FROM experiment_memberships WHERE experiment_id = ?", [heron]),
  });

  expect(asked.toSorted()).toEqual(["heron-two", "wren-one"]);
  const { runs, readings, status } = rows(opened);
  for (const table of [runs, readings, status])
    expect(new Set(table.map((row) => (row as { experiment: string }).experiment))).toEqual(
      new Set([wren])
    );
});

test("a refresh of a read model with no experiment member keeps every stored record", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const before = rows(opened);
  opened.db.run("DELETE FROM experiment_memberships");

  await refresh(opened, fakeReader({}).reader, { observedAt: secondRead });

  expect(before.status).toHaveLength(1);
  expect(rows(opened)).toEqual(before);
});

const columns = "experiment_id, host, session_id, title, role, started_at, ended_at, evidence";

/** Stages the read model's members as the core does, with `experiment` added as a new one. */
function stageWith(opened: Model, experiment: string) {
  opened.db.run("DELETE FROM stage_experiment_memberships");
  opened.db.run(
    `INSERT INTO stage_experiment_memberships (${columns}) SELECT ${columns} FROM experiment_memberships`
  );
  opened.db.run(
    `INSERT INTO stage_experiment_memberships (${columns})
     VALUES (?, 'box-1', 's-new', NULL, 'prover', ?, NULL, '["experiment_path"]')`,
    [experiment, span.from]
  );
}

test("reads in the same refresh the record of a launcher experiment new in this generation", async () => {
  using opened = model([wren]);
  stageWith(opened, oak);
  const { asked, reader } = fakeReader({
    "wren-one": wrenRecord,
    [oak]: { ...wrenRecord, experiment: oak },
  });

  await refresh(opened, reader, {
    members: "stage_experiment_memberships",
    // The core publishes the generation's members before the steps write.
    beforeWrite: () =>
      opened.db.run(
        `INSERT INTO experiment_memberships (${columns})
         SELECT ${columns} FROM stage_experiment_memberships WHERE experiment_id = ?`,
        [oak]
      ),
  });

  expect(asked.toSorted()).toEqual([oak, "wren-one"]);
  expect(rows(opened).status).toEqual([
    expect.objectContaining({ experiment: wren, observed_at: firstRead }),
    expect.objectContaining({ experiment: oak, observed_at: firstRead }),
  ]);
});

test("the launcher-label rule reads the published members unless a step gives the generation's", () => {
  using opened = model([oak, mixed], (experiment) =>
    experiment === mixed ? '["experiment_path", "experiment_repository"]' : evidenceOf(experiment)
  );
  stageWith(opened, "ash-trial");
  const staged = "SELECT * FROM stage_experiment_memberships";

  // An existing caller passes no source, and gets the answer it got before from the published rows.
  expect(experimentIdOf(opened.db, oak)).toEqual({ experimentId: oak, reason: null });
  expect(experimentIdOf(opened.db, mixed)).toEqual({
    experimentId: null,
    reason: expect.stringMatching(/no launcher label/),
  });
  expect(experimentIdOf(opened.db, "ash-trial")).toEqual({
    experimentId: null,
    reason: expect.stringMatching(/no launcher label/),
  });
  expect(experimentIdOf(opened.db, "ash-trial", staged)).toEqual({
    experimentId: "ash-trial",
    reason: null,
  });
  for (const experiment of [oak, mixed])
    expect(experimentIdOf(opened.db, experiment, staged)).toEqual(
      experimentIdOf(opened.db, experiment)
    );
});

test("reads the experiments never tried first, then the one tried longest ago, then the one read longest ago", async () => {
  using opened = model(["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"]);
  for (const [experiment, observedAt, failedAt] of [
    ["ab-one", secondRead, null],
    ["ef-three", firstRead, null],
    // A failed read is an attempt: it goes behind the read longest ago, and ahead of a good read
    // made at the same time.
    ["gh-four", firstRead, secondRead],
    ["ij-five", null, secondRead],
    ["kl-six", secondRead, null],
  ] as const)
    opened.db.run(
      "INSERT INTO experiment_record_status (experiment, observed_at, failed_at) VALUES (?, ?, ?)",
      [experiment, observedAt, failedAt]
    );
  const asked: string[] = [];
  const reader: MlflowReader = {
    async readRecord(experiment) {
      asked.push(experiment);
      return noRun(experiment);
    },
  };

  await refresh(opened, reader, { observedAt: secondRead + 600_000 });

  expect(asked).toEqual(["cd-two", "ef-three", "ij-five", "gh-four", "ab-one", "kl-six"]);
});

test("reads that never finish do not keep the other experiments waiting", async () => {
  const stuck = ["ab-one", "cd-two", "ef-three", "gh-four"];
  using opened = model([...stuck, "ij-five"]);
  const asked: string[] = [];
  const reader: MlflowReader = {
    async readRecord(experiment, signal) {
      asked.push(experiment);
      if (!stuck.includes(experiment)) return noRun(experiment);
      const { promise, reject } = Promise.withResolvers<RunRecord>();
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };

  await refresh(opened, reader, { budgetMs: 400 });
  await refresh(opened, reader, { observedAt: secondRead, budgetMs: 400 });

  expect(asked).toContain("ij-five");
});

test("after a refresh whose time ran out, the next reads first the experiments it did not reach", async () => {
  const experiments = ["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"];
  using opened = model(experiments);
  /** A reader that answers its first `answers` reads and holds the rest until the step ends them. */
  const answering = (answers: number) => {
    const asked: string[] = [];
    const reader: MlflowReader = {
      async readRecord(experiment, signal) {
        asked.push(experiment);
        if (asked.length <= answers) return noRun(experiment);
        const { promise, reject } = Promise.withResolvers<RunRecord>();
        signal.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    return { asked, reader };
  };
  const readAt = () =>
    opened.db
      .query<{ experiment: string; observedAt: number | null }, []>(
        "SELECT experiment, observed_at AS observedAt FROM experiment_record_status ORDER BY experiment"
      )
      .all();

  await refresh(opened, answering(2).reader, { budgetMs: 400 });
  const reached = readAt().flatMap((row) => (row.observedAt === null ? [] : [row.experiment]));
  const second = answering(4);
  await refresh(opened, second.reader, { observedAt: secondRead, budgetMs: 400 });

  expect(reached).toHaveLength(2);
  expect(second.asked.slice(0, 4)).toEqual(experiments.filter((id) => !reached.includes(id)));
  expect(readAt().filter((row) => row.observedAt === null)).toEqual([]);
});

test("a refresh whose time runs out stores nothing for the experiments whose read did not start", async () => {
  const experiments = Array.from({ length: 10 }, (_, index) => `exp-${index + 10}`);
  using opened = model(experiments);
  const asked: string[] = [];
  const holding: MlflowReader = {
    async readRecord(experiment, signal) {
      asked.push(experiment);
      const { promise, reject } = Promise.withResolvers<RunRecord>();
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };

  await refresh(opened, holding, { budgetMs: 400 });
  const stored = opened.db
    .query<{ experiment: string }, []>(
      "SELECT experiment FROM experiment_record_status ORDER BY experiment"
    )
    .all()
    .map(({ experiment }) => experiment);

  expect(asked.length).toBeLessThan(experiments.length);
  expect(stored).toEqual([...asked].sort());
});

test("a refresh stops starting reads once the readings it holds fill one write, and the next reads the rest first", async () => {
  const experiments = ["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"];
  using opened = model(experiments);
  const reading = () => {
    const asked: string[] = [];
    const reader: MlflowReader = {
      async readRecord(experiment) {
        asked.push(experiment);
        // Three reading rows: two metrics at the first reading and one at the second.
        return { ...wrenRecord, experiment };
      },
    };
    return { asked, reader };
  };
  const readAt = () =>
    opened.db
      .query<{ experiment: string }, [number]>(
        "SELECT experiment FROM experiment_record_status WHERE observed_at = ? ORDER BY experiment"
      )
      .all(firstRead)
      .map((row) => row.experiment);

  const first = reading();
  const prepared = await refresh(opened, first.reader, { rowsPerWrite: 3 });
  const second = reading();
  await refresh(opened, second.reader, { observedAt: secondRead, rowsPerWrite: 3 });

  // The four reads that start together all finish, and none starts after the first fills the write.
  expect(first.asked).toEqual(["ab-one", "cd-two", "ef-three", "gh-four"]);
  expect(
    prepared.map((surface) => ("reason" in surface ? surface.reason : surface.surface))
  ).toEqual([recordSurface]);
  expect(second.asked).toEqual(["ij-five", "kl-six", "ab-one", "cd-two"]);
  expect(readAt()).toEqual(["ef-three", "gh-four"]);
});

test("each refresh reads with a reader of its own, so it gets the MLflow credential once", async () => {
  const experiments = ["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"];
  using opened = model(experiments);
  const hosts: string[] = [];
  const request = async (url: URL) => {
    hosts.push(url.hostname);
    if (url.hostname === "metadata.google.internal") return new Response("fixture.id-token_1\n");
    if (url.pathname.endsWith("/experiments/get-by-name"))
      return Response.json({ experiment: { experiment_id: "512" } });
    if (url.pathname.endsWith("/runs/search"))
      return Response.json({ runs: [{ info: { run_id: wrenRunId, run_name: "Wren one" } }] });
    return Response.json({});
  };
  // The service builds its refresh steps once and runs them for every refresh, as here.
  const step = recordRefresh(
    createMlflowReaders(
      {
        ACTIVITY_MLFLOW_URL: "https://mlflow.example.test",
        ACTIVITY_MLFLOW_EXPERIMENT: "fixture-proof-runs",
        ACTIVITY_MLFLOW_AUDIENCE: "fixture-audience",
      },
      request
    )
  );
  const readAt = opened.db.query<{ experiments: number }, [number]>(
    "SELECT count(*) AS experiments FROM experiment_record_status WHERE observed_at = ?"
  );
  const credentials: number[] = [];
  const read: Array<{ experiments: number } | null> = [];
  for (const observedAt of [firstRead, secondRead]) {
    const prepared = await prepareSurfaces(
      opened.db,
      surfaceGenerationRead(opened.db, "experiment_memberships"),
      [step],
      { ...span, observedAt, previous: null },
      new AbortController().signal,
      60_000
    );
    opened.db.transaction(() => writeSurfaces(opened.db, prepared, "g", observedAt, 60_000))();
    credentials.push(hosts.filter((host) => host === "metadata.google.internal").length);
    read.push(readAt.get(observedAt));
  }

  expect(read).toEqual([{ experiments: 6 }, { experiments: 6 }]);
  expect(credentials).toEqual([1, 2]);
});

test("keeps the last good record after a failed read and stores the failure's reason and time", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const good = rows(opened);
  const refused: RunRecord = {
    experiment: "wren-one",
    state: "unknown",
    runId: null,
    runName: null,
    repository: null,
    reason: "MLflow refused the read: HTTP 503",
    failure: "read",
  };

  await refresh(opened, fakeReader({ "wren-one": refused }).reader, { observedAt: secondRead });

  const after = rows(opened);
  expect({ runs: after.runs, readings: after.readings }).toEqual({
    runs: good.runs,
    readings: good.readings,
  });
  expect(after.status).toEqual([
    {
      experiment: wren,
      observed_at: firstRead,
      failed_at: secondRead,
      reason: "MLflow refused the read: HTTP 503",
      failure: "read",
      answer_reason: null,
    },
  ]);
});

/** A read that failed after the search found one run, which it names. */
const historyFailed = (run: Pick<RunRecord, "runId" | "runName" | "repository">): RunRecord => ({
  experiment: "wren-one",
  state: "unknown",
  ...run,
  reason: "MLflow failed the read: HTTP 502",
  failure: "read",
});

test("a failed read that names the run stores the run when none is stored, and shows it with the failure", async () => {
  using opened = model([wren]);
  const named = { runId: wrenRunId, runName: "Wren one", repository: "fixture-birds/wren-lab" };

  await refresh(opened, fakeReader({ "wren-one": historyFailed(named) }).reader);

  expect(rows(opened).runs).toEqual([
    {
      experiment: wren,
      record_experiment: "wren-one",
      run_id: wrenRunId,
      run_name: "Wren one",
      repository: "fixture-birds/wren-lab",
    },
  ]);
  const { record, source } = readExperimentRecord(opened.db, [wren], span.from, span.to);
  expect(record.runs).toEqual([
    {
      experiment: "wren-one",
      ...named,
      readings: [],
      reason: "MLflow failed the read: HTTP 502",
      version: null,
    },
  ]);
  expect(source).toEqual({
    observedAt: null,
    version: null,
    reason: "wren-one: MLflow failed the read: HTTP 502",
  });
});

test("a failed read that names another run keeps the stored run of the last good read", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const good = rows(opened);
  const other = {
    runId: "0a1b2c3d4e5f40617283940a1b2c3d4e",
    runName: "Wren two",
    repository: "fixture-birds/other-lab",
  };

  await refresh(opened, fakeReader({ "wren-one": historyFailed(other) }).reader, {
    observedAt: secondRead,
  });

  expect(rows(opened).runs).toEqual(good.runs);
  const { runs } = readExperimentRecord(opened.db, [wren], span.from, span.to).record;
  expect(runs.map(({ runId, readings }) => [runId, readings.length])).toEqual([[wrenRunId, 2]]);
});

test("a failed read after MLflow's answer was the cause keeps that answer's reason on the record", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": noRun("wren-one") }).reader);
  const unnamed = { runId: null, runName: null, repository: null };

  await refresh(opened, fakeReader({ "wren-one": historyFailed(unnamed) }).reader, {
    observedAt: secondRead,
  });

  const { record, source } = readExperimentRecord(opened.db, [wren], span.from, span.to);
  expect(record.runs).toEqual([
    {
      experiment: "wren-one",
      ...unnamed,
      readings: [],
      reason: noRun("wren-one").reason,
      version: null,
    },
  ]);
  expect(source).toEqual({
    observedAt: iso(firstRead),
    version: null,
    reason: "wren-one: MLflow failed the read: HTTP 502",
  });
});

test("a refresh that fails as a whole puts its failure beside the kept record", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const throwing: MlflowReader = {
    async readRecord() {
      throw new Error("the test's reader fails");
    },
  };

  await refresh(opened, throwing, { observedAt: secondRead });

  const failure = surfacePreparation(opened.db, recordSurface)?.reason;
  const { source } = readExperimentRecord(opened.db, [wren], span.from, span.to);
  expect(failure).toEqual(expect.any(String));
  expect(source).toEqual({
    observedAt: iso(firstRead),
    version: "2033-05-02T07:30:00.000Z",
    reason: expect.stringContaining(String(failure)),
  });
});

test("puts the unknown record in place of the last one when MLflow's answer is the cause", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const twoRuns: RunRecord = {
    experiment: "wren-one",
    state: "unknown",
    runId: wrenRunId,
    runName: "Wren one",
    repository: "fixture-birds/wren-lab",
    reason: "MLflow holds a value that is not a finite number",
    failure: "answer",
  };

  await refresh(opened, fakeReader({ "wren-one": twoRuns }).reader, { observedAt: secondRead });

  expect(rows(opened)).toEqual({
    runs: [
      {
        experiment: wren,
        record_experiment: "wren-one",
        run_id: wrenRunId,
        run_name: "Wren one",
        repository: "fixture-birds/wren-lab",
      },
    ],
    readings: [],
    status: [
      {
        experiment: wren,
        observed_at: secondRead,
        failed_at: null,
        reason: "MLflow holds a value that is not a finite number",
        failure: "answer",
        answer_reason: "MLflow holds a value that is not a finite number",
      },
    ],
  });
});

test("stores unknown for each experiment without configuration, sends nothing and keeps the step", async () => {
  using opened = model([wren, heron]);
  const sent: URL[] = [];
  const reader = createMlflowReader({}, async (url) => {
    sent.push(url);
    return new Response("the test sends no request", { status: 599 });
  });

  const prepared = await refresh(opened, reader);

  expect(sent).toEqual([]);
  expect(
    prepared.map((surface) => ("reason" in surface ? surface.reason : surface.surface))
  ).toEqual([recordSurface]);
  const { runs, readings, status } = rows(opened);
  expect({ runs, readings }).toEqual({ runs: [], readings: [] });
  // The reason names the setting to make.
  expect(status).toEqual(
    [heron, wren].map((experiment) => ({
      experiment,
      observed_at: null,
      failed_at: firstRead,
      reason: expect.stringMatching(/\bACTIVITY_MLFLOW_URL\b/),
      failure: "read",
      answer_reason: null,
    }))
  );
});

test("reads four experiments at once, and no more", async () => {
  const experiments = ["ab", "cd", "ef", "gh", "ij", "kl"];
  using opened = model(experiments.map((id) => `linux-exp-${id}`));
  let reading = 0;
  let atOnce = 0;
  const reader: MlflowReader = {
    async readRecord(experiment) {
      reading += 1;
      atOnce = Math.max(atOnce, reading);
      // Each read gives the loop a turn, so a step that reads one at a time never passes one.
      await Promise.resolve();
      reading -= 1;
      return noRun(experiment);
    },
  };

  await refresh(opened, reader);

  expect(atOnce).toBe(4);
  expect(rows(opened).status).toHaveLength(experiments.length);
});

test("a read the budget ends keeps the last good record and says the read did not finish", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const good = rows(opened);
  const waiting = createMlflowReader(
    {
      ACTIVITY_MLFLOW_URL: "https://mlflow.example.test",
      ACTIVITY_MLFLOW_EXPERIMENT: "fixture-proof-runs",
      ACTIVITY_MLFLOW_AUDIENCE: "fixture-audience",
    },
    // The step's own deadline ends this read, so the reader waits for the abort the step sends.
    (_url, init) => {
      const { promise, reject } = Promise.withResolvers<Response>();
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason), { once: true });
      return promise;
    }
  );

  const prepared = await refresh(opened, waiting, { observedAt: secondRead, budgetMs: 400 });

  expect(
    prepared.map((surface) => ("reason" in surface ? surface.reason : surface.surface))
  ).toEqual([recordSurface]);
  const after = rows(opened);
  expect({ runs: after.runs, readings: after.readings }).toEqual({
    runs: good.runs,
    readings: good.readings,
  });
  expect(after.status).toEqual([
    {
      experiment: wren,
      observed_at: firstRead,
      failed_at: secondRead,
      // The cause: the refresh's time ended before the read did.
      reason: expect.stringMatching(/did not finish.*time/),
      failure: "read",
      answer_reason: null,
    },
  ]);
});
