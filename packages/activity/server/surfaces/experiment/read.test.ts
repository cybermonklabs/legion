import { describe, expect, spyOn, test } from "bun:test";
import { experimentScopeOf, type Scope } from "../../../shared/contract";
import { workTimeClassification } from "../../../shared/timeline";
import { type Model, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { experimentScopeSql, iso, withSelection, workNotMeasuredSql } from "../../selection";
import type { StoreReader } from "../../sources/store";
import { TimelineRead, workCoverageByHost } from "../timeline/read";
import { type Experiment, experimentSchema, modelCostUnverified, noToolHistory } from "./contract";
import { gradesRefresh, gradesSurface } from "./grades";
import { mergeFactsRefresh } from "./merge-facts";
import { coverage as mergeCoverage, mergeRow } from "./merge-facts.fixture";
import { mergeFactsSurface } from "./merges";
import * as experimentRead from "./read";
import {
  at,
  caseMetrics,
  certify,
  day,
  experimentModel,
  fixtureProject,
  hour,
  measured,
  mergesRead,
  noCoverage,
  prepared,
  pullMerged,
  read,
  readExact,
  readLabel,
  reasonKind,
  recordStored,
  roleOf,
  sessionOf,
  standalone,
  uncounted,
  unmeasured,
  workHour,
} from "./read.fixture";
import { recordExperimentOf } from "./record";

const removeFixtureRecoveryFailure = (
  model: Model,
  member: readonly [string, string] = uncounted
) => model.db.run("DELETE FROM uncounted_work WHERE (host, session_id) = (?, ?)", [...member]);

const selection = {
  scope: { kind: "experiments" as const, ids: ["forest-exp-a"] },
  window: { from: iso(day.from), to: iso(day.to) },
};
const gapRows = (model: Model) => {
  const { members, bindings } = experimentScopeSql(
    model.db,
    "g",
    selection.scope,
    day.from,
    day.to
  );
  return experimentRead.readWorkGaps(
    model.db,
    `WITH ${members} SELECT * FROM scoped_experiment_members`,
    bindings
  );
};

test("the item sends tool time, model cost and every cost figure as unknown, each with its own reason", () => {
  using model = experimentModel();
  removeFixtureRecoveryFailure(model);
  removeFixtureRecoveryFailure(model, unmeasured);
  workHour(model, measured, day.from + hour);
  workHour(model, uncounted, day.from + hour);
  const { item, canonicalCost } = withSelection(model, selection, (selected) =>
    experimentRead.readExperimentWithCost(model.db, selected, { project: fixtureProject })
  );
  expect(item.tools).toEqual({ state: "notRead", hosts: [], reason: noToolHistory });
  expect(item.cost).toEqual({
    usd: null,
    usdReason: modelCostUnverified,
    unpriced: null,
    uncosted: null,
  });
  expect(item.others).toBeNull();
  expect(item.roles.map(({ usd, usdReason }) => ({ usd, usdReason }))).toEqual([
    { usd: null, usdReason: modelCostUnverified },
    { usd: null, usdReason: modelCostUnverified },
  ]);
  const listed = item.roles.flatMap(({ top }) => top);
  expect(listed.length).toBeGreaterThan(0);
  for (const session of listed)
    expect(session).toMatchObject({ usd: null, usdReason: modelCostUnverified, tools: [] });
  expect(item.notes).toContain(modelCostUnverified);
  expect(item.notes).not.toContain(noToolHistory);
  expect(item.sources.calls).toEqual({ observedAt: null, reason: null });
  expect(canonicalCost).toEqual({ displayed: null, micros: null, reason: modelCostUnverified });
});

test("fractional comparison bounds retain the whole work hours inside them", () => {
  using model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  model.db.run("DELETE FROM uncounted_work");
  workHour(model, measured, day.from + hour, 1_800_000);

  const from = day.from + hour / 2;
  const to = from + 2 * hour;
  expect(read(model, { from, to }).total.parts?.work).toBe(1_800_000);

  const result = withSelection(model, selection, (selected) =>
    experimentRead.readExperiment(
      model.db,
      {
        ...selected,
        from: from + 0.25,
        to: to + 0.25,
        bindings: { ...selected.bindings, from: from + 0.25, to: to + 0.25 },
      },
      { project: fixtureProject }
    )
  );
  expect(result.total.parts?.work).toBe(1_800_000);
});

describe("an experiment read of the read model", () => {
  test("counts as not measured only a session with uncounted work and no work coverage", () => {
    using model = experimentModel();
    const experiment = read(model);
    expect(experiment.total).toMatchObject({ sessions: 4, unmeasured: 1 });
    expect(
      Object.fromEntries(experiment.roles.map((role) => [role.role, role.unmeasured]))
    ).toEqual({ prover: 1, reviewer: 0 });
  });

  test("leaves the sessions not measured unknown while either record is of another generation", () => {
    for (const stamp of ["work_sums_generation_id", "uncounted_work_generation_id"]) {
      using model = experimentModel();
      model.db.run(`UPDATE generation SET ${stamp} = 'f'`);
      const experiment = read(model);
      expect({ stamp, total: experiment.total.unmeasured }).toEqual({ stamp, total: null });
      expect(experiment.roles.map((role) => role.unmeasured)).toEqual([null, null]);
    }
  });

  test("its coverage names each host of its sessions, and no host of another experiment", () => {
    using model = experimentModel();
    const { coverage } = read(model).receipt;
    const hosts = [...new Set(coverage.flatMap((item) => (item.host === null ? [] : [item.host])))];
    expect(hosts.sort()).toEqual(["box-1", "box-2"]);
  });

  test("takes each source's age from its own preparation", () => {
    using model = experimentModel();
    mergesRead(model);
    prepared(model, mergeFactsSurface(fixtureProject), "g", day.to + 20 * hour);
    prepared(model, gradesSurface, "f", day.from + 6 * hour, "the grades read failed");
    for (const [index, hours] of [3, 9, 15].entries())
      pullMerged(model, index + 1, day.from + hours * hour);
    const experiment = read(model);
    expect(experiment.sources).toMatchObject({
      calls: { observedAt: null, reason: null },
      merges: {
        observedAt: iso(day.to + 20 * hour),
        version: "v1",
        publishedAt: iso(day.to + hour),
        reason: null,
      },
    });
    expect({
      observedAt: experiment.sources.grades.observedAt,
      reason: typeof experiment.sources.grades.reason,
      oldReason: experiment.sources.grades.reason === "the grades read failed",
    }).toEqual({ observedAt: null, reason: "string", oldReason: false });
    expect(experiment.mergedPulls.merges).toBe(3);
  });

  test("counts the agents' work, not their waiting, and the window's merged pull requests apart from it", () => {
    using model = experimentModel();
    removeFixtureRecoveryFailure(model);
    removeFixtureRecoveryFailure(model, unmeasured);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    mergesRead(model);
    pullMerged(model, 1, day.from + 3 * hour);
    pullMerged(model, 2, day.from + 9 * hour);
    const worked = (start: number, state: string, ms: number) =>
      model.db.run("INSERT INTO work_hours VALUES ('box-1', 'measured', ?, ?, ?, ?, 0, NULL)", [
        day.from + start * hour,
        state,
        workTimeClassification.classifierVersion,
        ms,
      ]);
    worked(1, "model", hour);
    worked(2, "model", hour);
    worked(3, "message_wait", hour / 2);
    const experiment = read(model);
    expect(experiment.total.parts).toMatchObject({ work: 2 * hour, waiting: hour / 2 });
    expect(experiment.mergedPulls.merges).toBe(2);
  });

  test("while the merges are unknown, the merged pull requests are unknown with their reason, and the grader's counts keep their own", () => {
    using model = experimentModel();
    pullMerged(model, 1, day.from + 3 * hour);
    const experiment = read(model);
    expect(experiment.mergedPulls.merges).toBeNull();
    expect(experiment.mergedPulls.reason).not.toBeNull();
    expect(experiment.mergedPulls.pulls).toEqual([]);
    // The fixture holds no record: each grader count is unknown with the record's reason, never
    // the merges' reason and never a merge count.
    for (const count of [experiment.proofs.points, experiment.proofs.functions]) {
      expect(count.added).toBeNull();
      expect(count.reason).not.toBeNull();
      expect(count.reason).not.toBe(experiment.mergedPulls.reason);
    }
  });

  test("dates the sessions by the data set's end, the time its data age counts from", () => {
    using model = experimentModel();
    const experiment = read(model);
    expect(experiment.sources.sessions.observedAt).toBe(iso(day.to));
    expect(experiment.receipt.dataThrough).toBe(iso(day.to));
  });

  test("with an experiment of the scope that has no launcher label, merges and grader counts are unknown, and old grade rows give no grade", () => {
    using model = experimentModel();
    mergesRead(model);
    prepared(model, gradesSurface, "g", day.to);
    pullMerged(model, 1, day.from + 3 * hour);
    model.db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, registered)
       VALUES ('acme/forest-exp-a', 'run-1', 'c1', ?1, ?1, 80, 1), ('acme/forest-exp-a', 'run-2', 'c2', ?2, ?2, 90, 1)`,
      [day.from - hour, day.from + 4 * hour]
    );
    const alone = read(model);
    expect({ merges: alone.mergedPulls.merges, graded: alone.graded }).toEqual({
      merges: 1,
      graded: { reason: "the selected experiment's scoped grades have not been read" },
    });
    const mixed = read(model, day, ["forest-exp-a", "pine-two"]);
    expect({ merges: mixed.mergedPulls.merges, graded: mixed.graded }).toEqual({
      merges: null,
      graded: { reason: "grades are shown for one selected experiment at a time" },
    });
    expect(mixed.proofs.points).toMatchObject({ added: null, end: null });
    expect(mixed.proofs.functions).toMatchObject({ added: null, end: null });
    expect(mixed.mergedPulls.reason).toContain("pine-two");
  });
});

// Two labels of one project whose sessions share one repository folder, beside a launch of exp-a
// in that folder. The folder names exp-a, so the deleted repository rule would have given every
// session to one experiment. Fails if the item read refuses a label, selects by the folder or the
// launch, or asks the merge and grade reads for anything but the label's ID in the label's project.
describe("the item read of a project's experiment label", () => {
  const week = 168 * hour;
  const folder = "acme/exp-a";
  const observedAt = day.to + 2 * hour;
  const cut = { ...day, previous: null, observedAt };
  const merged: Record<string, [string, number, string][]> = {
    "exp-a": [
      ["a-1", 1, "2026-12-26 03:00:00.000"],
      ["a-2", 2, "2026-12-26 09:00:00.000"],
    ],
    "exp-b": [["b-3", 3, "2026-12-26 05:00:00.000"]],
  };
  const graded: Record<string, [string, number, number][]> = {
    "exp-a": [
      ["a-before", day.from - hour, 10],
      ["a-last", day.from + 2 * hour, 19],
    ],
    "exp-b": [
      ["b-before", day.from - hour, 30],
      ["b-last", day.from + 3 * hour, 35],
    ],
  };
  const gradeCoverage = (experiment: string, fields: Record<string, unknown> = {}) => ({
    kind: "coverage",
    project: "ACME",
    measure: "boot",
    experiment_id: experiment,
    run_key: `${experiment}-attempt`,
    state: "complete",
    reason: null,
    covered_from: day.from - week,
    covered_until: day.to,
    listed_at: day.to,
    ...fields,
  });
  const grade = (experiment: string, commit: string, pushed: number, functions: number) =>
    gradeCoverage(experiment, {
      kind: "grade",
      state: "graded",
      repository_id: "4001",
      repo: folder,
      branch: "topic",
      commit,
      release_slug: "v1",
      release_commit: "release-v1",
      run_id: String(Bun.hash.crc32(commit) + 1),
      run_attempt: 1,
      result_count: 1,
      pushed_at: String(pushed),
      graded_at: String(pushed + hour),
      loaded_at: String(pushed + 2 * hour),
      grade_failed: 0,
      checked: {
        "built.functions": functions,
        "built.proofs": functions + 10,
        "built.links": functions + 20,
        points: 1,
      },
      totals: { functions: 9000, proofs: 9000, links: 9000, points: 90 },
      evidence: { build: "ok", collector: "ok" },
    });
  const asked: string[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    const experiment = String(params.experiment_id);
    const grades = sql.includes("experiment_grade_facts_scoped");
    asked.push(`${grades ? "grades" : "merges"} ${experiment} ${params.since}`);
    const rows = grades
      ? [
          gradeCoverage(experiment),
          ...(graded[experiment] ?? [])
            .filter(([, pushed]) => pushed >= Number(params.since) && pushed < Number(params.until))
            .map(([commit, pushed, functions]) => grade(experiment, commit, pushed, functions)),
        ]
      : [
          mergeCoverage({ project: "ACME", experimentId: experiment, repo: folder }),
          ...(merged[experiment] ?? []).map(([sha, number, at]) =>
            mergeRow(sha, number, at, { project: "ACME", experimentId: experiment, repo: folder })
          ),
        ];
    for (const row of rows) yield decode(row);
  };

  async function labelModel() {
    const model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships");
    for (const [experiment, session, evidence] of [
      ["ACME/experiment:exp-a", "a-root", '["issue_label"]'],
      ["ACME/experiment:exp-a", "a-sub", '["issue_label"]'],
      ["ACME/experiment:exp-b", "b-root", '["issue_label"]'],
      ["exp-a", "launched-a", '["experiment_path"]'],
    ] as const) {
      model.db.run(
        "INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, ?, 'prover', ?, NULL, ?)",
        [experiment, session, folder, day.from, evidence]
      );
      model.db.run("INSERT INTO session_spans VALUES ('box-1', ?, ?, ?)", [
        session,
        day.from,
        day.to,
      ]);
      // A role lists only a session whose work the model measured, so each member gets an hour.
      model.db.run("INSERT INTO session_work_coverage VALUES ('box-1', ?, ?)", [session, day.to]);
      workHour(model, ["box-1", session], day.from);
    }
    const steps = await prepareSurfaces(
      model.db,
      surfaceGenerationRead(model.db, "experiment_memberships"),
      [mergeFactsRefresh(store, "ACME"), gradesRefresh(store, "ACME")],
      cut,
      new AbortController().signal,
      surfaceStepBudgetMs
    );
    writeSurfaces(model.db, steps, "g", observedAt, surfaceStepBudgetMs);
    return model;
  }
  const shown = (experiment: Experiment) => ({
    sessions: experiment.roles.flatMap((role) => role.top.map((session) => session.sessionId)),
    total: experiment.total.sessions,
    pulls: experiment.mergedPulls.pulls.map((pull) => pull.number).sort(),
    merges: experiment.mergedPulls.merges,
    grades: experiment.graded.measures?.flatMap(({ runs }) => runs?.map(({ commit }) => commit)),
    added: experiment.graded.measures?.map(({ added }) => added?.functions),
  });

  test("each of two labels sharing one repository folder reads only its own sessions, merges and grades", async () => {
    using model = await labelModel();
    expect([
      shown(readLabel(model, "experiment:exp-a")),
      shown(readLabel(model, "experiment:exp-b")),
    ]).toEqual([
      {
        sessions: ["a-root", "a-sub"],
        total: 2,
        pulls: [1, 2],
        merges: 2,
        grades: ["a-last"],
        added: [9],
      },
      {
        sessions: ["b-root"],
        total: 1,
        pulls: [3],
        merges: 1,
        grades: ["b-last"],
        added: [5],
      },
    ]);
    expect(asked.toSorted()).toEqual(
      [
        `grades exp-a ${day.from - week}`,
        `grades exp-a ${day.from}`,
        `grades exp-b ${day.from - week}`,
        `grades exp-b ${day.from}`,
        "merges exp-a 2026-12-26 00:00:00.000",
        "merges exp-b 2026-12-26 00:00:00.000",
      ].toSorted()
    );
  });

  test("a label's item read shows the record stored for the label, which is kept under the label's experiment ID", async () => {
    using model = await labelModel();
    const key = "ACME/experiment:exp-a";
    expect(recordExperimentOf(model.db, key)).toEqual({ record: "exp-a", reason: null });
    recordStored(model, {
      experiment: key,
      recordExperiment: "exp-a",
      readings: [{ at: day.from + hour, step: 3, values: { "checked.points": 7 } }],
    });
    const { record } = readLabel(model, "experiment:exp-a");
    expect(record.runs.map(({ experiment, readings }) => [experiment, readings])).toEqual([
      ["exp-a", [{ at: iso(day.from + hour), step: 3, values: { "checked.points": 7 } }]],
    ]);
    expect(
      readLabel(model, "experiment:exp-b").record.runs.map(({ readings }) => readings)
    ).toEqual([[]]);
  });
});

// A launch and its project's label of the same ID are one experiment under two membership keys,
// and a second project's label belongs to that project alone. Fails if the project's list repeats
// an experiment, shows another project's, or shows a value whose item read counts other sessions.
describe("the experiments a project's list shows", () => {
  const page = { limit: 10, offset: 0 };
  const window = { from: iso(day.from), to: iso(day.to) };
  function listModel() {
    const model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships");
    for (const [experiment, session, evidence] of [
      ["ACME/experiment:exp-a", "a-root", '["issue_label"]'],
      ["ACME/experiment:exp-a", "a-sub", '["issue_label"]'],
      ["ACME/experiment:exp-b", "b-root", '["issue_label"]'],
      ["OTHER/experiment:exp-c", "c-root", '["issue_label"]'],
      ["exp-a", "launched-a", '["experiment_path"]'],
    ] as const) {
      model.db.run(
        "INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, 'acme/exp-a', 'prover', ?, NULL, ?)",
        [experiment, session, day.from, evidence]
      );
      model.db.run("INSERT INTO session_spans VALUES ('box-1', ?, ?, ?)", [
        session,
        day.from,
        day.to,
      ]);
    }
    return model;
  }
  const listed = (model: Model, scope: Scope) =>
    withSelection(model, { scope, window }, (selected) =>
      experimentRead.readExperimentList(model.db, selected, page)
    );
  const selectedAgain = (model: Model, value: string) =>
    withSelection(model, { scope: experimentScopeOf([value]), window }, (selected) =>
      experimentRead.readExperiment(model.db, selected, { project: fixtureProject })
    ).total.sessions;

  test("a project shows each of its experiments once, under a value whose item read counts the same sessions", () => {
    using model = listModel();
    const list = listed(model, { kind: "project", project: "ACME" });
    expect({
      total: list.total,
      items: list.items.map(({ experiment, sessions }) => ({ experiment, sessions })),
      selectedAgain: list.items.map(({ experiment }) => selectedAgain(model, experiment)),
    }).toEqual({
      total: 2,
      items: [
        { experiment: "ACME/experiment:exp-a", sessions: 2 },
        { experiment: "ACME/experiment:exp-b", sessions: 1 },
      ],
      selectedAgain: [2, 1],
    });
  });

  test("its control: every scope but a project's shows the launch and both projects' labels", () => {
    using model = listModel();
    expect(listed(model, { kind: "all" }).items.map(({ experiment }) => experiment)).toEqual([
      "ACME/experiment:exp-a",
      "ACME/experiment:exp-b",
      "OTHER/experiment:exp-c",
      "exp-a",
    ]);
  });
});

describe("the count and both figures for each proof over a window's whole hours", () => {
  const window = { from: day.from + 6 * hour, to: day.from + 12 * hour };
  const worked = (model: Model, start: number) =>
    model.db.run("INSERT INTO work_hours VALUES ('box-1', 'measured', ?, 'model', ?, ?, 0, NULL)", [
      start,
      workTimeClassification.classifierVersion,
      hour,
    ]);
  const edges = () => {
    const model = experimentModel();
    removeFixtureRecoveryFailure(model);
    removeFixtureRecoveryFailure(model, unmeasured);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    mergesRead(model);
    pullMerged(model, 1, window.from - 1);
    pullMerged(model, 2, window.from + 30_000);
    pullMerged(model, 3, window.to - 30 * 60_000);
    pullMerged(model, 4, window.to);
    for (const start of [window.from - hour, window.from, window.to - hour, window.to])
      worked(model, start);
    return model;
  };

  test("merges in the first minute and the last hour count, one just before the window or at its end does not, and the work is the window's hours alone", () => {
    using model = edges();
    const experiment = read(model, window);
    expect({
      merges: experiment.mergedPulls.merges,
      pulls: experiment.mergedPulls.pulls.map((pull) => pull.number),
      work: experiment.total.parts?.work,
      usd: experiment.cost.usd,
      usdReason: experiment.cost.usdReason,
    }).toEqual({
      merges: 2,
      pulls: [2, 3],
      work: 2 * hour,
      usd: null,
      usdReason: modelCostUnverified,
    });
  });
});

describe("work certified for only part of a session's time in the window", () => {
  const spanOf = (
    model: Model,
    [host, session]: readonly [string, string],
    from: number,
    to: number
  ) =>
    model.db.run(
      "UPDATE session_spans SET from_at = ?, to_at = ? WHERE host = ? AND session_id = ?",
      [from, to, host, session]
    );
  const workModel = () => {
    const model = experimentModel();
    mergesRead(model);
    pullMerged(model, 1, day.from + 3 * hour);
    return model;
  };
  const workOf = (experiment: Experiment) => ({
    figures: {
      total: experiment.total.parts?.work ?? null,
      prover: roleOf(experiment, "prover")?.parts?.work ?? null,
      reviewer: roleOf(experiment, "reviewer")?.parts?.work ?? null,
      measured: sessionOf(experiment, "measured")?.workMs ?? null,
      uncounted: sessionOf(experiment, "uncounted")?.workMs ?? null,
    },
    reasons: {
      total: reasonKind(experiment.total.workMsReason),
      prover: reasonKind(roleOf(experiment, "prover")?.workMsReason),
      reviewer: reasonKind(roleOf(experiment, "reviewer")?.workMsReason),
      measured: reasonKind(sessionOf(experiment, "measured")?.workMsReason),
      uncounted: reasonKind(sessionOf(experiment, "uncounted")?.workMsReason),
    },
  });
  const wholePeriods = (model: Model) => {
    spanOf(model, measured, day.from + 2 * hour, day.to);
    for (const start of [2, 3]) workHour(model, measured, day.from + start * hour);
    spanOf(model, uncounted, day.from, day.from + 3 * hour);
    certify(model, uncounted, day.from + 5 * hour);
    for (const start of [0, 1, 2]) workHour(model, uncounted, day.from + start * hour);
  };
  const intervalsComplete = (model: Model) => {
    model.db.run("DELETE FROM uncounted_work");
    model.db.run(
      "INSERT INTO coverage VALUES ('intervals', 'box-1', ?1, 'complete', NULL, ?1), ('intervals', 'box-2', ?1, 'complete', NULL, ?1)",
      [day.to]
    );
  };
  const receiptOf = (experiment: Experiment, source: string) =>
    Object.fromEntries(
      experiment.receipt.coverage
        .filter((entry) => entry.source === source && entry.host !== null)
        .map(({ host, state, detail }) => [host, { state, detail }])
    );
  const workReasons = (experiment: Experiment, role: string, session: string) => [
    experiment.total.workMsReason,
    roleOf(experiment, role)?.workMsReason,
    sessionOf(experiment, session)?.workMsReason,
  ];

  test("failed work recovery makes the kept work unknown and leaves the cost reasons as they were", () => {
    using model = workModel();
    intervalsComplete(model);
    model.db.run(
      "DELETE FROM experiment_memberships WHERE session_id IN ('no-coverage', 'unmeasured')"
    );
    for (const start of [1, 2]) workHour(model, measured, day.from + start * hour);
    for (const start of [1, 2, 3]) workHour(model, uncounted, day.from + start * hour);

    const control = read(model);
    model.db.run(
      "INSERT INTO uncounted_work VALUES ('box-2', 'uncounted', 'recovery_unavailable')"
    );
    const failed = read(model);

    expect(workOf(control)).toEqual({
      figures: {
        total: 5 * hour,
        prover: 2 * hour,
        reviewer: 3 * hour,
        measured: 2 * hour,
        uncounted: 3 * hour,
      },
      reasons: {
        total: null,
        prover: null,
        reviewer: null,
        measured: null,
        uncounted: null,
      },
    });
    expect(workOf(failed)).toEqual({
      figures: {
        total: null,
        prover: 2 * hour,
        reviewer: null,
        measured: 2 * hour,
        uncounted: null,
      },
      reasons: {
        total: "string",
        prover: null,
        reviewer: "string",
        measured: null,
        uncounted: "string",
      },
    });
    expect(receiptOf(control, "intervals")).toEqual({
      "box-1": { state: "complete", detail: null },
      "box-2": { state: "complete", detail: null },
    });
    expect(receiptOf(failed, "intervals")).toEqual({
      "box-1": { state: "complete", detail: null },
      "box-2": { state: "partial", detail: expect.stringMatching(standalone(1)) },
    });
    expect(gapRows(model)).toEqual([
      { role: "reviewer", host: "box-2", sessionId: "uncounted", gap: "recovery" },
    ]);
    const [reason, roleReason, sessionReason] = workReasons(failed, "reviewer", uncounted[1]);
    expect(reason).toMatch(standalone(1));
    expect(roleReason).toMatch(standalone(1));
    expect(sessionReason).toMatch(/\S/);
    const costs = [control, failed].map((result) => [
      result.cost?.usd,
      result.cost?.usdReason,
      roleOf(result, "reviewer")?.usd,
      roleOf(result, "reviewer")?.usdReason,
      sessionOf(result, "uncounted")?.usd,
      sessionOf(result, "uncounted")?.usdReason,
    ]);
    const unknownCosts = [
      null,
      modelCostUnverified,
      null,
      modelCostUnverified,
      null,
      modelCostUnverified,
    ];
    expect(costs).toEqual([unknownCosts, unknownCosts]);

    model.db.run("UPDATE generation SET uncounted_work_generation_id = 'stale'");
    expect(workOf(read(model))).toEqual(workOf(control));
  });

  test("a failed work recovery with no certificate makes the kept work unknown, as one with a certificate does", () => {
    using model = workModel();
    intervalsComplete(model);
    certify(model, noCoverage, day.to);
    workHour(model, measured, day.from + hour);
    workHour(model, uncounted, day.from + hour);
    model.db.run(
      "UPDATE experiment_memberships SET role = 'reviewer' WHERE session_id = 'unmeasured'"
    );
    model.db.run("INSERT INTO uncounted_work VALUES ('box-2', 'unmeasured', 'waiting')");
    const waiting = read(model);
    expect(waiting.total).toMatchObject({
      parts: { work: 2 * hour },
      workMsReason: null,
      unmeasured: 1,
    });
    expect(roleOf(waiting, "reviewer")).toMatchObject({ workMsReason: null, unmeasured: 1 });

    model.db.run(
      "UPDATE uncounted_work SET cause = 'recovery_unavailable' WHERE session_id = 'unmeasured'"
    );
    const failed = read(model);
    expect(failed.total).toMatchObject({
      parts: null,
      workMsReason: expect.stringMatching(standalone(1)),
    });
    expect(roleOf(failed, "reviewer")).toMatchObject({
      parts: null,
      states: null,
      workMsReason: expect.stringMatching(standalone(1)),
    });
    expect(roleOf(failed, "prover")).toMatchObject({ parts: { work: hour }, workMsReason: null });
    expect(sessionOf(failed, unmeasured[1])).toBeUndefined();
    expect(failed.cost).toEqual(waiting.cost);
    expect(gapRows(model)).toEqual([
      { role: "reviewer", host: "box-2", sessionId: "unmeasured", gap: "recovery" },
    ]);
  });

  test("Experiment gaps or unmeasured sessions account for Timeline partial work on each host", () => {
    using model = workModel();
    intervalsComplete(model);
    model.db.run(`INSERT INTO uncounted_work VALUES
      ('box-1', 'no-coverage', 'refused'), ('box-2', 'unmeasured', 'recovery_unavailable'),
      ('box-2', 'uncounted', 'waiting'), ('box-3', 'elsewhere', 'unmeasured')`);
    model.db.run("DELETE FROM session_work_coverage WHERE session_id = 'uncounted'");
    model.db.run(
      `UPDATE experiment_memberships SET experiment_id = 'forest-exp-a',
        evidence = '["experiment_path"]' WHERE host = 'box-3'`
    );
    model.db.run("INSERT INTO coverage VALUES ('transcripts', 'box-3', ?1, 'complete', NULL, ?1)", [
      day.to,
    ]);
    const { members, bindings } = experimentScopeSql(
      model.db,
      "g",
      selection.scope,
      day.from,
      day.to
    );
    const base = `WITH ${members}, population AS (
      SELECT '' AS rowKey, host, session_id, from_at, to_at FROM scoped_experiment_members
    )`;
    const timeline = model.db
      .query<{ host: string; partialWorkSessions: number }, typeof bindings>(
        `${base}, ${workCoverageByHost("session_spans")}
         SELECT host, partialWorkSessions FROM work_coverage_by_host ORDER BY host`
      )
      .all(bindings);
    const experiment = gapRows(model);
    expect(experiment).toEqual([
      { role: "prover", host: "box-2", sessionId: "unmeasured", gap: "recovery" },
    ]);
    const notMeasured = model.db
      .query<{ host: string; sessionId: string }, typeof bindings>(
        `${base} SELECT DISTINCT p.host, p.session_id AS sessionId
         FROM population p WHERE ${workNotMeasuredSql("p")} ORDER BY p.host, p.session_id`
      )
      .all(bindings);
    expect(notMeasured).toEqual([
      { host: "box-1", sessionId: "no-coverage" },
      { host: "box-2", sessionId: "uncounted" },
      { host: "box-2", sessionId: "unmeasured" },
      { host: "box-3", sessionId: "elsewhere" },
    ]);
    expect(read(model).total.unmeasured).toBe(4);
    expect(timeline).toEqual([
      { host: "box-1", partialWorkSessions: 1 },
      { host: "box-2", partialWorkSessions: 2 },
      { host: "box-3", partialWorkSessions: 1 },
    ]);
    for (const { host, partialWorkSessions } of timeline) {
      const ids = [...experiment, ...notMeasured]
        .filter((row) => row.host === host)
        .map((row) => row.sessionId);
      expect({ host, count: new Set(ids).size }).toEqual({ host, count: partialWorkSessions });
    }
  });

  test("a role with no recorded work has no state totals and gives a reason", () => {
    using model = workModel();
    intervalsComplete(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    workHour(model, measured, day.from + hour);
    const result = read(model);
    expect(roleOf(result, "reviewer")).toMatchObject({
      parts: null,
      states: null,
      workMsReason: expect.stringMatching(/\S/),
    });
    expect(roleOf(result, "prover")).toMatchObject({
      parts: { work: hour },
      states: { model: hour },
      workMsReason: null,
    });
  });

  test("a verified lagging cutoff of a non-idle host is stated beside the work it limits, and the work stays known", () => {
    using model = workModel();
    intervalsComplete(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    wholePeriods(model);
    spanOf(model, measured, day.from + 2 * hour, day.from + 6 * hour);
    spanOf(model, noCoverage, day.from, day.from + 6 * hour);
    const phases = [
      ["covered", day.to, null],
      ["lagged", day.to - 4 * hour, "2026-12-26T20:00:00.000Z"],
      ["fresh lag", day.to - 60_000, "2026-12-26T23:59:00.000Z"],
      ["idle", day.from + 8 * hour, null],
      ["held", null, null],
      ["restored", day.to, null],
    ] as const;
    const age = read(model).sources.sessions;
    for (const [phase, cutoff, expected] of phases) {
      model.db.run(
        "UPDATE coverage SET complete_through = ? WHERE source = 'transcripts' AND host = 'box-1'",
        [cutoff]
      );
      const result = read(model);
      const prover = roleOf(result, "prover");
      const session = sessionOf(result, measured[1]);
      expect({
        phase,
        through: [
          result.total.workMeasuredThrough,
          prover?.workMeasuredThrough,
          session?.workMeasuredThrough,
        ],
        work: [result.total.parts?.work ?? null, prover?.parts?.work ?? null, session?.workMs],
      }).toEqual({
        phase,
        through: [expected, expected, expected],
        work: cutoff === null ? [null, null, null] : [5 * hour, 2 * hour, 2 * hour],
      });
      expect(roleOf(result, "reviewer")?.workMeasuredThrough).toBeNull();
      expect(sessionOf(result, uncounted[1])?.workMeasuredThrough).toBeNull();
      expect(result.sources.sessions).toEqual(age);
      if (phase === "lagged") {
        const timeline = withSelection(model, selection, (read) =>
          new TimelineRead(model, read).totals(false)
        );
        expect(timeline.totals.activityThrough).toBe(expected);
        expect(result.total.workMeasuredThrough).toBe(timeline.totals.activityThrough);
      }
    }
    model.db.run(
      "UPDATE coverage SET complete_through = ? WHERE source = 'transcripts' AND host = 'box-1'",
      [day.to - 4 * hour]
    );
    for (let index = 0; index < 8; index++) {
      const id = `covered-${index}`;
      model.db.run(
        `INSERT INTO experiment_memberships
        VALUES ('forest-exp-a', 'box-2', ?, NULL, 'prover', ?, NULL, '["experiment_path"]')`,
        [id, day.from]
      );
      model.db.run("INSERT INTO session_spans VALUES ('box-2', ?, ?, ?)", [id, day.from, day.to]);
      certify(model, ["box-2", id], day.to);
      for (const start of [1, 2, 3]) workHour(model, ["box-2", id], day.from + start * hour);
    }
    const mixed = read(model);
    expect(
      roleOf(mixed, "prover")?.top.map(({ host, workMeasuredThrough }) => [
        host,
        workMeasuredThrough,
      ])
    ).toEqual(Array.from({ length: 8 }, () => ["box-2", null]));
    expect([mixed.total.workMeasuredThrough, roleOf(mixed, "prover")?.workMeasuredThrough]).toEqual(
      ["2026-12-26T20:00:00.000Z", "2026-12-26T20:00:00.000Z"]
    );
    expect(roleOf(mixed, "reviewer")?.workMeasuredThrough).toBeNull();
  });

  test("failed work recovery appears once beside an independent short certification on the same host", () => {
    using model = workModel();
    intervalsComplete(model);
    wholePeriods(model);
    certify(model, noCoverage, day.to);
    certify(model, unmeasured, day.to);
    workHour(model, unmeasured, day.from + hour);
    model.db.run(
      "INSERT INTO uncounted_work VALUES ('box-2', 'uncounted', 'recovery_unavailable')"
    );
    const failed = read(model);

    certify(model, uncounted, day.from + 2 * hour);
    const sameSessionShort = read(model);
    expect(workOf(sameSessionShort)).toEqual(workOf(failed));
    expect(sameSessionShort.total.workMsReason).toBe(failed.total.workMsReason);
    expect(receiptOf(sameSessionShort, "intervals")).toEqual(receiptOf(failed, "intervals"));

    certify(model, unmeasured, day.from + 2 * hour);
    const mixed = read(model);
    expect(gapRows(model)).toEqual([
      { role: "reviewer", host: "box-2", sessionId: "uncounted", gap: "recovery" },
      { role: "prover", host: "box-2", sessionId: "unmeasured", gap: "short" },
    ]);
    const short = roleOf(mixed, "prover")?.workMsReason;
    const recovery = roleOf(mixed, "reviewer")?.workMsReason;
    expect(short).toMatch(standalone(1));
    expect(recovery).toMatch(standalone(1));
    expect(short).not.toBe(recovery);
    expect(mixed.total.workMsReason?.match(new RegExp(standalone(1).source, "g"))).toHaveLength(2);
    expect(receiptOf(failed, "intervals")["box-2"]).toMatchObject({
      state: "partial",
      detail: expect.stringMatching(standalone(1)),
    });
    expect(receiptOf(mixed, "intervals")["box-2"]?.state).toBe("partial");
    expect(
      receiptOf(mixed, "intervals")["box-2"]?.detail?.match(new RegExp(standalone(1).source, "g"))
    ).toHaveLength(2);
  });

  test("failed work recovery outside the selected experiment or window leaves measured zero known", () => {
    using model = workModel();
    intervalsComplete(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    const window = { from: day.from + hour, to: day.to };
    const outside = ["box-3", "elsewhere"] as const;
    spanOf(model, uncounted, day.from, window.from);
    certify(model, uncounted, window.from);
    workHour(model, uncounted, day.from);
    certify(model, outside, day.to);
    workHour(model, outside, window.from);
    model.db.run(
      "INSERT INTO work_hours VALUES ('box-1', 'measured', ?, 'message_wait', ?, ?, 0, NULL)",
      [window.from, workTimeClassification.classifierVersion, hour]
    );

    const control = read(model, window);
    model.db.run(`INSERT INTO uncounted_work VALUES
      ('box-2', 'uncounted', 'recovery_unavailable'), ('box-3', 'elsewhere', 'recovery_unavailable')`);
    const failed = read(model, window);
    expect(workOf(control).figures.total).toBe(0);
    expect(control.mergedPulls.merges).toBe(1);
    expect(workOf(failed)).toEqual(workOf(control));
    expect(receiptOf(failed, "intervals")).toEqual(receiptOf(control, "intervals"));
  });

  test("work stays unknown when a session may have continued past its certification", () => {
    using model = workModel();
    intervalsComplete(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    spanOf(model, measured, day.from + 2 * hour, day.from + 5 * hour);
    for (const start of [2, 3, 4]) workHour(model, measured, day.from + start * hour);
    workHour(model, uncounted, day.from + hour);
    certify(model, measured, day.from + 7 * hour);
    const closed = read(model);
    certify(model, measured, day.from + 5.5 * hour);
    const possiblyOpen = read(model);
    expect(gapRows(model)).toEqual([
      { role: "prover", host: "box-1", sessionId: "measured", gap: "short" },
    ]);
    const withinCertification = read(model, { from: day.from, to: day.from + 5 * hour });

    const figures = (experiment: Experiment) => [
      experiment.total.parts?.work ?? null,
      roleOf(experiment, "prover")?.parts?.work ?? null,
      sessionOf(experiment, measured[1])?.workMs ?? null,
    ];
    expect([figures(closed), figures(possiblyOpen), figures(withinCertification)]).toEqual([
      [4 * hour, 3 * hour, 3 * hour],
      [null, null, null],
      [4 * hour, 3 * hour, 3 * hour],
    ]);
    const [short, shortRole, shortSession] = workReasons(possiblyOpen, "prover", measured[1]);
    expect(short).toMatch(standalone(1));
    expect(shortRole).toMatch(standalone(1));
    expect(shortSession).toMatch(/\S/);
    expect(roleOf(possiblyOpen, "reviewer")).toMatchObject({
      parts: { work: hour },
      states: { model: hour },
      workMsReason: null,
    });
    expect(roleOf(possiblyOpen, "prover")?.states).toBeNull();
    expect(receiptOf(closed, "intervals")["box-1"]).toEqual({ state: "complete", detail: null });
    expect(receiptOf(possiblyOpen, "intervals")["box-1"]).toEqual({
      state: "partial",
      detail: expect.stringMatching(standalone(1)),
    });
    expect(receiptOf(possiblyOpen, "intervals")[uncounted[0]]).toEqual(
      receiptOf(closed, "intervals")[uncounted[0]]
    );
  });

  test("a session whose certified time stops inside its time in the window makes the total, its role's, its own and the per-proof work unknown, each with a reason, and its host's intervals receipt partial; another role and another host's receipt stay known", () => {
    using model = workModel();
    intervalsComplete(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    for (const start of [0, 1]) workHour(model, measured, day.from + start * hour);
    for (const start of [0, 1, 2]) workHour(model, uncounted, day.from + start * hour);
    const control = read(model);
    certify(model, measured, day.from + hour);
    const experiment = read(model);
    expect(workOf(experiment)).toEqual({
      figures: {
        total: null,
        prover: null,
        reviewer: 3 * hour,
        measured: null,
        uncounted: 3 * hour,
      },
      reasons: {
        total: "string",
        prover: "string",
        reviewer: null,
        measured: "string",
        uncounted: null,
      },
    });
    expect(experiment.total.workMsReason).toMatch(standalone(1));
    expect(experiment.total.workMsReason).not.toMatch(standalone(2));
    expect(receiptOf(control, "intervals")["box-1"]).toEqual({ state: "complete", detail: null });
    expect(receiptOf(experiment, "intervals")["box-1"]).toEqual({
      state: "partial",
      detail: expect.stringMatching(standalone(1)),
    });
    certify(model, noCoverage, day.from + hour);
    workHour(model, noCoverage, day.from);
    const two = read(model);
    expect(two.total.workMsReason).toMatch(standalone(2));
    expect(two.total.workMsReason).not.toMatch(standalone(1));
    expect(roleOf(two, "prover")?.workMsReason).toMatch(standalone(2));
    expect(receiptOf(two, "intervals")["box-1"]?.detail).toMatch(standalone(2));
    expect([
      receiptOf(control, "intervals")["box-2"]?.state,
      receiptOf(experiment, "intervals")["box-2"],
      receiptOf(experiment, "transcripts"),
    ]).toEqual([
      "complete",
      receiptOf(control, "intervals")["box-2"],
      receiptOf(control, "transcripts"),
    ]);
  });

  test("its control: sessions certified across their whole belonging period, one starting late and one ending early, keep every figure known with no reason, and each host's intervals receipt complete", () => {
    using model = workModel();
    wholePeriods(model);
    intervalsComplete(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    const experiment = read(model);
    expect(receiptOf(experiment, "intervals")).toEqual({
      "box-1": { state: "complete", detail: null },
      "box-2": { state: "complete", detail: null },
    });
    expect(workOf(experiment)).toEqual({
      figures: {
        total: 5 * hour,
        prover: 2 * hour,
        reviewer: 3 * hour,
        measured: 2 * hour,
        uncounted: 3 * hour,
      },
      reasons: {
        total: null,
        prover: null,
        reviewer: null,
        measured: null,
        uncounted: null,
      },
    });
  });

  test("certification that stops inside the period of the session that ends early makes its role unknown, and the other role stays known; its host's unknown intervals receipt stays unknown and names the cause", () => {
    using model = workModel();
    wholePeriods(model);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    model.db.run("DELETE FROM uncounted_work");
    const detail = "The second fixture host kept its previous interval receipt.";
    model.db.run("INSERT INTO coverage VALUES ('intervals', 'box-2', NULL, 'unknown', ?, NULL)", [
      detail,
    ]);
    const control = read(model);
    certify(model, uncounted, day.from + 2 * hour);
    const experiment = read(model);
    expect(experiment.total.workMsReason).toMatch(standalone(1));
    expect(receiptOf(control, "intervals")["box-2"]).toEqual({ state: "unknown", detail });
    expect(receiptOf(experiment, "intervals")["box-2"]?.state).toBe("unknown");
    expect(receiptOf(experiment, "intervals")["box-2"]?.detail).toContain(detail);
    expect(receiptOf(experiment, "intervals")["box-2"]?.detail).toMatch(standalone(1));
    expect(receiptOf(experiment, "intervals")["box-1"]).toEqual(
      receiptOf(control, "intervals")["box-1"]
    );
    expect(workOf(experiment)).toEqual({
      figures: {
        total: null,
        prover: 2 * hour,
        reviewer: null,
        measured: 2 * hour,
        uncounted: null,
      },
      reasons: {
        total: "string",
        prover: null,
        reviewer: "string",
        measured: null,
        uncounted: "string",
      },
    });
  });

  test("work retained from an earlier data set counts as certified only from its retained start through its retained end", () => {
    using model = workModel();
    removeFixtureRecoveryFailure(model);
    removeFixtureRecoveryFailure(model, unmeasured);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    for (const start of [0, 1, 2]) workHour(model, measured, day.from + start * hour);
    model.db.run(
      "INSERT INTO session_work_history VALUES ('g', 'box-1', 'measured', ?, ?, 0, NULL, NULL)",
      [day.from, day.from + 2 * hour]
    );
    const endsShort = workOf(read(model));
    model.db.run("UPDATE session_work_history SET from_at = ?, to_at = ?", [
      day.from + hour,
      day.to,
    ]);
    const startsLate = workOf(read(model));
    model.db.run("UPDATE session_work_history SET from_at = ?", [day.from]);
    const retainedWhole = workOf(read(model));
    expect(
      [endsShort, startsLate, retainedWhole].map(({ figures, reasons }) => [
        figures.total,
        figures.measured,
        reasons.total,
        reasons.measured,
      ])
    ).toEqual([
      [null, null, "string", "string"],
      [null, null, "string", "string"],
      [3 * hour, 3 * hour, null, null],
    ]);
  });
});

test("the total work shown is the sum of the two roles' work", () => {
  using model = experimentModel();
  removeFixtureRecoveryFailure(model);
  removeFixtureRecoveryFailure(model, unmeasured);
  for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
  workHour(model, measured, day.from + 2 * hour, 1);
  workHour(model, uncounted, day.from + 3 * hour, 2);
  const experiment = read(model);
  expect({
    total: experiment.total.parts?.work,
    roles: [roleOf(experiment, "prover")?.parts?.work, roleOf(experiment, "reviewer")?.parts?.work],
  }).toEqual({ total: 3, roles: [1, 2] });
});

test("the merges source takes an opaque version and a publication time, each null or absent in an older answer", () => {
  using model = experimentModel();
  const experiment = read(model);
  const parses = (merges: Record<string, unknown>) =>
    experimentSchema.safeParse({
      ...experiment,
      sources: {
        ...experiment.sources,
        merges: { observedAt: iso(day.to), reason: null, ...merges },
      },
    }).success;
  expect([
    parses({ version: "v1", publishedAt: iso(day.to) }),
    parses({ version: null, publishedAt: null }),
    parses({}),
    parses({ version: "v1", publishedAt: "v1" }),
    parses({ version: "" }),
  ]).toEqual([true, true, true, false, false]);
});

test("the model cost is always an object: its counts may be null, and a null cost or a negative count is refused", () => {
  using model = experimentModel();
  const experiment = read(model);
  const parses = (cost: unknown) => experimentSchema.safeParse({ ...experiment, cost }).success;
  const unknown = { usd: null, usdReason: modelCostUnverified, unpriced: null, uncosted: null };
  expect([
    parses(unknown),
    parses({ usd: 1.5, usdReason: null, unpriced: 0, uncosted: 0 }),
    parses(null),
    parses({ ...unknown, unpriced: -1 }),
    parses({ ...unknown, uncosted: 0.5 }),
    parses({ ...unknown, modelCalls: null }),
  ]).toEqual([true, true, false, false, false, false]);
});

describe("the experiment's own record", () => {
  const before = { at: at("2026-12-25T23:00:00Z"), step: 4, values: { "checked.points": 3 } };
  const first = {
    at: at("2026-12-26T06:00:00Z"),
    step: 11,
    values: { "checked.points": 0, "total.points": 12 },
  };
  const second = {
    at: at("2026-12-26T18:30:00Z"),
    step: 17,
    values: { "checked.built.proofs": 31, "total.functions": 480 },
  };
  const atTheEnd = { at: day.to, step: 23, values: { "checked.points": 9 } };
  const readings = [before, first, second, atTheEnd];
  const run = {
    experiment: "a-run",
    runId: "5e0b7c3d9a1f42d8b6c0e7a9d3f15b84",
    runName: "A run",
    repository: "fixture-orchard/pear-lab",
  };

  test("shows the run and each reading of the window with its time, step and values, a 0 as 0", () => {
    using model = experimentModel();
    recordStored(model, { readings });
    const experiment = read(model);
    expect(experimentSchema.safeParse(experiment).success).toBe(true);
    expect(experiment.record).toEqual({
      metrics: caseMetrics,
      runs: [
        {
          ...run,
          readings: [
            {
              at: "2026-12-26T06:00:00.000Z",
              step: 11,
              values: { "checked.points": 0, "total.points": 12 },
            },
            {
              at: "2026-12-26T18:30:00.000Z",
              step: 17,
              values: { "checked.built.proofs": 31, "total.functions": 480 },
            },
          ],
          reason: null,
          version: "2026-12-26T18:30:00.000Z",
        },
      ],
      reason: null,
    });
    expect(experiment.sources.record).toEqual({
      observedAt: iso(day.to + hour),
      version: "2026-12-26T18:30:00.000Z",
      reason: null,
    });
  });

  test("the record's metrics are the shared cases' eleven keys, and the answer refuses any other name", () => {
    using model = experimentModel();
    recordStored(model, { readings });
    const experiment = read(model);
    const parses = (metrics: readonly string[]) =>
      experimentSchema.safeParse({ ...experiment, record: { ...experiment.record, metrics } })
        .success;
    expect(experiment.record.metrics).toEqual(caseMetrics);
    expect([parses(caseMetrics), parses([...caseMetrics, "fixture.points"])]).toEqual([
      true,
      false,
    ]);
  });

  test("an experiment with no stored record reads unknown with a reason, and no reading", () => {
    using model = experimentModel();
    const { record, sources } = read(model);
    expect(record.runs).toEqual([
      {
        experiment: "forest-exp-a",
        runId: null,
        runName: null,
        repository: null,
        readings: [],
        reason: expect.any(String),
        version: null,
      },
    ]);
    expect({ reason: reasonKind(record.reason), source: sources.record }).toEqual({
      reason: "string",
      source: { observedAt: null, version: null, reason: expect.any(String) },
    });
  });

  test("a run with no reading in the window reads unknown with its reason, not 0", () => {
    using model = experimentModel();
    recordStored(model, { readings: [before] });
    const { record } = read(model);
    expect(record.runs).toEqual([
      { ...run, readings: [], reason: expect.any(String), version: null },
    ]);
    expect(record.runs[0]?.reason).toContain("2026-12-25T23:00:00.000Z");
  });

  test("a reading exactly at the window's start is in the window", () => {
    using model = experimentModel();
    recordStored(model, { readings: [before, first, second] });
    const { record } = readExact(model, {
      from: "2026-12-26T06:00:00Z",
      to: "2026-12-27T00:00:00Z",
    });
    expect(record.runs[0]?.readings.map(({ at, step }) => [at, step])).toEqual([
      ["2026-12-26T06:00:00.000Z", 11],
      ["2026-12-26T18:30:00.000Z", 17],
    ]);
  });

  test("a start a nanosecond after a reading's millisecond leaves that reading out, and names it as the newest before the window", () => {
    using model = experimentModel();
    recordStored(model, { readings: [before, first, second] });
    const after = (to: string) =>
      readExact(model, { from: "2026-12-26T06:00:00.000000001Z", to }).record.runs[0];
    expect(after("2026-12-27T00:00:00Z")?.readings.map(({ at, step }) => [at, step])).toEqual([
      ["2026-12-26T18:30:00.000Z", 17],
    ]);
    expect(after("2026-12-26T07:00:00Z")).toMatchObject({
      readings: [],
      reason: expect.stringContaining("2026-12-26T06:00:00.000Z"),
      version: null,
    });
  });

  test("a failed read keeps the last good record, with the failure beside it and the good read's time", () => {
    using model = experimentModel();
    const refused = "MLflow refused the read: HTTP 503";
    recordStored(model, {
      readings,
      failedAt: day.to + 2 * hour,
      reason: refused,
      failure: "read",
      failedRecord: "a-run-next",
    });
    const { record, sources } = read(model);
    expect(record.runs[0]).toMatchObject({ experiment: "a-run" });
    expect(record.runs[0]?.readings).toHaveLength(2);
    // The notice names the ID the failed read asked for, not the ID the kept record is under.
    expect(sources.record).toEqual({
      observedAt: iso(day.to + hour),
      version: "2026-12-26T18:30:00.000Z",
      reason: `a-run-next: ${refused}`,
    });
  });

  test("an unknown record from MLflow's own answer names the run it found and no reading", () => {
    using model = experimentModel();
    const twoRuns = "MLflow holds more than one run for experiment a-run";
    recordStored(model, { reason: twoRuns, failure: "answer" });
    const { record, sources } = read(model);
    expect(record.runs).toEqual([{ ...run, readings: [], reason: twoRuns, version: null }]);
    expect(sources.record).toEqual({
      observedAt: iso(day.to + hour),
      version: null,
      reason: null,
    });
  });

  test("the run's repository is shown for audit and selects nothing: the merges and grades stay", () => {
    using model = experimentModel();
    mergesRead(model);
    pullMerged(model, 41, day.from + 3 * hour);
    const withoutRecord = read(model);
    recordStored(model, { readings, repository: "fixture-thicket/sparrow-lab" });
    const experiment = read(model);
    expect({
      mergedPulls: experiment.mergedPulls,
      graded: experiment.graded,
      repository: experiment.record.runs[0]?.repository,
    }).toEqual({
      mergedPulls: withoutRecord.mergedPulls,
      graded: withoutRecord.graded,
      repository: "fixture-thicket/sparrow-lab",
    });
    expect(withoutRecord.mergedPulls.merges).toBe(1);
  });
});

test("a second item read on one connection changes no schema and prepares none of its statements again", () => {
  using model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  workHour(model, measured, day.from + hour);
  const schema = () =>
    model.db.query<{ schema_version: number }, []>("PRAGMA temp.schema_version").get()
      ?.schema_version;
  // The first read on a connection makes the read's tables; the second and third fill them.
  expect(read(model).total.sessions).toBe(1);
  const statements = new Map<string, unknown>();
  const preparedAgain: string[] = [];
  const query = model.db.query.bind(model.db);
  let first = true;
  const spy = spyOn(model.db, "query").mockImplementation((sql: string) => {
    const statement: unknown = query(sql);
    if (first) statements.set(sql, statement);
    else if (statements.get(sql) !== statement) preparedAgain.push(sql.slice(0, 80));
    // The cached statement again: a second call of `query` for one SQL text prepares nothing.
    return query(sql);
  });
  try {
    expect(read(model).total.sessions).toBe(1);
    const before = schema();
    first = false;
    expect(read(model).total.sessions).toBe(1);
    expect(schema()).toBe(before);
  } finally {
    spy.mockRestore();
  }
  // More statements than Bun keeps by default, so the check sees the connection's cache size.
  expect(statements.size).toBeGreaterThan(20);
  expect(
    model.db
      .query<{ name: string }, []>(
        "SELECT name FROM sqlite_temp_schema WHERE name LIKE 'experiment_read_%' ORDER BY name"
      )
      .all()
      .map(({ name }) => name)
  ).toEqual(["experiment_read_sessions", "experiment_read_shared"]);
  expect(preparedAgain).toEqual([]);
});
