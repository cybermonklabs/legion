import { expect, test } from "bun:test";
import { type Model, stageTables } from "../../model";
import { migrate } from "../../model/schema";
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
import { experimentIdOf, generationMembers } from "./merges";
import { readExperimentRecord, recordRefresh, recordSurface } from "./record";
import {
  evidenceOf,
  fakeReader,
  firstRead,
  heron,
  historyFailed,
  idleClock,
  mixed,
  model,
  noRun,
  oak,
  refresh,
  rows,
  secondRead,
  span,
  wren,
  wrenRecord,
  wrenRunId,
} from "./record.fixture";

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
        failed_record: null,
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
  stageTables(opened.db);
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
  const staged = generationMembers(
    surfaceGenerationRead(opened.db, "stage_experiment_memberships")
  );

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

  await refresh(opened, reader, { budgetMs: 400, clock: idleClock() });
  await refresh(opened, reader, { observedAt: secondRead, budgetMs: 400, clock: idleClock() });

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

  await refresh(opened, answering(2).reader, { budgetMs: 400, clock: idleClock() });
  const reached = readAt().flatMap((row) => (row.observedAt === null ? [] : [row.experiment]));
  const second = answering(4);
  await refresh(opened, second.reader, {
    observedAt: secondRead,
    budgetMs: 400,
    clock: idleClock(),
  });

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

  await refresh(opened, holding, { budgetMs: 400, clock: idleClock() });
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

// Fails if the count that stops the reads takes in the readings after the refresh's own time,
// which the write does not keep: they would end the reads before the write is full.
test("readings after the refresh's own time do not count toward a full write", async () => {
  using opened = model(["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"]);
  const asked: string[] = [];
  const late = { at: firstRead + 1, step: 99, values: { "checked.points": 9 } };
  const reader: MlflowReader = {
    async readRecord(experiment) {
      asked.push(experiment);
      // Three reading rows the write keeps, and one logged after the refresh's own time.
      return { ...wrenRecord, experiment, readings: [...wrenRecord.readings, late] };
    },
  };

  await refresh(opened, reader, { rowsPerWrite: 4 });

  // The first read to finish holds three rows, so one more read starts; the second fills the write.
  expect(asked).toEqual(["ab-one", "cd-two", "ef-three", "gh-four", "ij-five"]);
  expect(
    opened.db
      .query<{ n: number }, [number]>(
        "SELECT count(*) AS n FROM experiment_record_readings WHERE at > ?"
      )
      .get(firstRead)?.n
  ).toBe(0);
});

// Fails if the count that stops the reads leaves out a reading at exactly the refresh's own time,
// which the write keeps: a refresh would then start reads past a full write.
test("a reading at exactly the refresh's own time counts toward a full write", async () => {
  using opened = model(["ab-one", "cd-two", "ef-three", "gh-four", "ij-five", "kl-six"]);
  const asked: string[] = [];
  const atStamp = { at: firstRead, step: 99, values: { "checked.points": 9 } };
  const reader: MlflowReader = {
    async readRecord(experiment) {
      asked.push(experiment);
      // Four reading rows the write keeps, the last at the refresh's own time.
      return { ...wrenRecord, experiment, readings: [...wrenRecord.readings, atStamp] };
    },
  };

  await refresh(opened, reader, { rowsPerWrite: 4 });

  // The first read to finish fills the write, so no read starts after the four that start together.
  expect(asked).toEqual(["ab-one", "cd-two", "ef-three", "gh-four"]);
  expect(
    opened.db
      .query<{ n: number }, [number]>(
        "SELECT count(*) AS n FROM experiment_record_readings WHERE at = ?"
      )
      .get(firstRead)?.n
  ).toBe(4);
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
      failed_record: "wren-one",
    },
  ]);

  // The next good read clears the failure and the ID it asked for.
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader, {
    observedAt: secondRead + 60_000,
  });
  expect(rows(opened).status).toEqual([
    expect.objectContaining({ failed_at: null, failure: null, failed_record: null }),
  ]);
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
        failed_record: null,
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
      failed_record: experiment === wren ? "wren-one" : "heron-two",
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

  const prepared = await refresh(opened, waiting, {
    observedAt: secondRead,
    budgetMs: 400,
    clock: idleClock(),
  });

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
      failed_record: "wren-one",
    },
  ]);
});

/** The record's tables, each with its columns in order, as `pragma_table_info` gives them. */
const recordTables = (db: Model["db"]) =>
  Object.fromEntries(
    db
      .query<{ name: string }, []>(
        "SELECT name FROM sqlite_schema WHERE type = 'table' AND name LIKE 'experiment_record_%' ORDER BY name"
      )
      .all()
      .map(({ name }) => [
        name,
        db.query(`SELECT * FROM pragma_table_info('${name}') ORDER BY cid`).all(),
      ])
  );

test("a read model from before the record gains its tables in place, as a new model has them, and keeps its data", async () => {
  using fresh = model([]);
  using opened = model([wren]);
  const members = opened.db.query("SELECT * FROM experiment_memberships").all();
  // The model as it was before experiment.019: no record table, and neither migration recorded.
  for (const table of Object.keys(recordTables(opened.db))) opened.db.run(`DROP TABLE ${table}`);
  opened.db.run(
    "DELETE FROM schema_migrations WHERE id IN ('experiment.019', 'experiment.record.002', 'experiment.record.003')"
  );
  expect(recordTables(opened.db)).toEqual({});

  migrate(opened.db, migrations);
  migrate(opened.db, migrations);

  expect(recordTables(opened.db)).toEqual(recordTables(fresh.db));
  expect(opened.db.query("SELECT * FROM experiment_memberships").all()).toEqual(members);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  expect(rows(opened).runs).toEqual([expect.objectContaining({ run_id: wrenRunId })]);
});

test("a read model whose experiment.019 ran before the failed read's ID was kept gains that column and keeps its record", async () => {
  using fresh = model([]);
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  // That experiment.019 made the status table without `failed_record`, and no repair ran after it.
  opened.db.run("ALTER TABLE experiment_record_status DROP COLUMN failed_record");
  opened.db.run(
    "DELETE FROM schema_migrations WHERE id IN ('experiment.record.002', 'experiment.record.003')"
  );
  const before = rows(opened);

  migrate(opened.db, migrations);

  expect(recordTables(opened.db)).toEqual(recordTables(fresh.db));
  expect(rows(opened)).toEqual({
    ...before,
    status: before.status.map((row) => ({ ...(row as object), failed_record: null })),
  });
  const failed = historyFailed({ runId: null, runName: null, repository: null });
  await refresh(opened, fakeReader({ "wren-one": failed }).reader, { observedAt: secondRead });
  expect(rows(opened).status).toEqual([
    expect.objectContaining({ failure: "read", failed_record: "wren-one" }),
  ]);
});

test("a read model whose experiment.019 ran before MLflow's own reason was kept gains both later columns and keeps its record", async () => {
  using fresh = model([]);
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  // That experiment.019 made the status table with neither `answer_reason` nor `failed_record`.
  opened.db.run("ALTER TABLE experiment_record_status DROP COLUMN failed_record");
  opened.db.run("ALTER TABLE experiment_record_status DROP COLUMN answer_reason");
  opened.db.run(
    "DELETE FROM schema_migrations WHERE id IN ('experiment.record.002', 'experiment.record.003')"
  );
  const before = rows(opened);

  migrate(opened.db, migrations);

  expect(recordTables(opened.db)).toEqual(recordTables(fresh.db));
  expect(rows(opened)).toEqual({
    ...before,
    status: before.status.map((row) => ({
      ...(row as object),
      answer_reason: null,
      failed_record: null,
    })),
  });
  const shown = readExperimentRecord(opened.db, [wren], span.from, span.to).record.runs[0];
  expect(shown?.readings).toHaveLength(wrenRecord.readings.length);
  const failed = historyFailed({ runId: null, runName: null, repository: null });
  await refresh(opened, fakeReader({ "wren-one": failed }).reader, { observedAt: secondRead });
  expect(rows(opened).status).toEqual([
    expect.objectContaining({ failure: "read", failed_record: "wren-one" }),
  ]);
});

test("stores only the readings at or before the refresh's own time, and the next refresh stores the later ones", async () => {
  using opened = model([wren]);
  const lateReadings = [
    { at: firstRead, step: 10, values: { "checked.points": 3 } },
    { at: firstRead + 1, step: 11, values: { "checked.points": 4 } },
    { at: firstRead + 60_000, step: 12, values: { "checked.points": 5 } },
  ];
  const answer = { ...wrenRecord, readings: [...wrenRecord.readings, ...lateReadings] };

  // MLflow answers after the refresh's own time, and holds readings logged since then.
  await refresh(opened, fakeReader({ "wren-one": answer }).reader);

  const stored = () =>
    opened.db
      .query<{ at: number }, []>("SELECT DISTINCT at FROM experiment_record_readings ORDER BY at")
      .all()
      .map(({ at }) => at);
  const early = wrenRecord.readings.map((reading) => reading.at);
  expect(stored()).toEqual([...early, firstRead]);
  const readAt = new Date(firstRead).toISOString();
  const past = readExperimentRecord(opened.db, [wren], span.from, secondRead).record.runs[0];
  expect(past?.readings.map((reading) => reading.at)).toEqual(
    [...early, firstRead].map((at) => new Date(at).toISOString())
  );
  expect(past?.reason).toEqual(expect.stringMatching(new RegExp(`${readAt}.*not read yet`)));

  await refresh(opened, fakeReader({ "wren-one": answer }).reader, { observedAt: secondRead });

  expect(stored()).toEqual([...early, ...lateReadings.map((reading) => reading.at)]);
});
