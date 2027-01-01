import { describe, expect, spyOn, test } from "bun:test";
import { experimentScopeOf, type Scope } from "../../../shared/contract";
import { workTimeClassification } from "../../../shared/timeline";
import { type Model, type SurfacePreparation, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { experimentScopeSql, iso, withSelection, workNotMeasuredSql } from "../../selection";
import type { StoreReader } from "../../sources/store";
import { TimelineRead, workCoverageByHost } from "../timeline/read";
import { type Experiment, experimentSchema } from "./contract";
import { gradesRefresh, gradesSurface } from "./grades";
import { mergeFactsRefresh } from "./merge-facts";
import { coverage as mergeCoverage, mergeRow } from "./merge-facts.fixture";
import { mergeFactsSurface } from "./merges";
import * as experimentRead from "./read";
import {
  at,
  caseMetrics,
  certify,
  costHour,
  day,
  experimentModel,
  fixtureProject,
  hour,
  measured,
  mergesRead,
  noCoverage,
  prepared,
  proofMerged,
  read,
  readExact,
  readLabel,
  reasonKind,
  recordStored,
  roleOf,
  sessionOf,
  standalone,
  tieOutside,
  toolHour,
  uncounted,
  unmeasured,
  workHour,
} from "./read.fixture";
import { recordExperimentOf } from "./record";
import { experimentSurface } from "./storage";

const { costedHours, perProofOf } = experimentRead;
const fixtureHost = "fixture-host.example.invalid";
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

function recordWaiting(model: Model, [host, sessionId]: readonly [string, string], start: number) {
  removeFixtureRecoveryFailure(model, [host, sessionId]);
  model.db.run("INSERT OR IGNORE INTO session_work_coverage VALUES (?, ?, ?)", [
    host,
    sessionId,
    day.to,
  ]);
  model.db.run("INSERT INTO work_hours VALUES (?, ?, ?, 'message_wait', ?, 1000, 0, NULL)", [
    host,
    sessionId,
    start,
    workTimeClassification.classifierVersion,
  ]);
}

describe("whether the window's tool time and model cost are read", () => {
  const from = at("2026-12-26T19:00:00Z");
  const to = at("2026-12-27T01:00:00Z");
  const kept = (observedAt: number, completeFrom: number | null = null): SurfacePreparation => ({
    generation: "g1",
    observedAt,
    completeFrom,
    failedAt: null,
    reason: null,
  });
  const readAfter = kept(at("2026-12-27T02:00:00Z"));

  test("a calls read past the window's end, complete from before it, holds every hour of it", () => {
    expect(costedHours(from, to, readAfter, [])).toEqual({ state: "costed" });
  });

  test("a calls read that stopped inside the window holds it only to that read", () => {
    const observed = at("2026-12-26T23:30:00Z");
    expect(costedHours(from, to, kept(observed), [])).toEqual({
      state: "partial",
      from,
      through: observed,
    });
  });

  test("calls loaded only from a later time hold the window from the whole hour after it", () => {
    expect(
      costedHours(from, to, kept(at("2026-12-27T02:00:00Z"), at("2026-12-26T21:30:00Z")), [])
    ).toEqual({ state: "partial", from: at("2026-12-26T22:00:00Z"), through: to });
  });

  test("calls never read, never kept, read before the window or loaded only from its end are not read for it", () => {
    for (const calls of [
      null,
      { ...readAfter, generation: null },
      kept(at("2026-12-26T18:30:00Z")),
      kept(at("2026-12-27T02:00:00Z"), to),
    ])
      expect(costedHours(from, to, calls, [])).toEqual({ state: "notRead", hosts: [] });
  });

  test("a host of the window's sessions whose calls were not read leaves the window not read, naming it", () => {
    expect(costedHours(from, to, readAfter, [fixtureHost])).toEqual({
      state: "notRead",
      hosts: [fixtureHost],
    });
  });

  test("and so it does where the calls read holds part of the window", () => {
    expect(costedHours(from, to, kept(at("2026-12-26T23:30:00Z")), [fixtureHost])).toEqual({
      state: "notRead",
      hosts: [fixtureHost],
    });
  });

  test("calls never read are not read for the window, named as not read yet rather than by host", () => {
    expect(costedHours(from, to, null, [fixtureHost])).toEqual({ state: "notRead", hosts: [] });
  });

  test("a saved hourly read keeps whole hours but cannot answer a partial hour", () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    costHour(model, measured, day.from, 13);
    toolHour(model, measured, day.from);
    const narrow = { from: day.from + 1, to: day.from + 2 };
    const never = read(model, narrow);
    prepared(model, experimentSurface, "g", day.to);
    const whole = read(model, { from: day.from, to: day.from + hour });
    const old = read(model, narrow);
    expect([whole.cost?.usd, old.cost, old.tools.state]).toEqual([13, null, "notRead"]);
    expect(old.tools.state !== "costed" && old.tools.reason).not.toEqual(
      never.tools.state !== "costed" && never.tools.reason
    );
  });

  test("the last timed call read's actual end limits coverage, including after a later failed refresh", () => {
    using model = experimentModel();
    const snapshotThrough = day.from + 20 * 60_000 + 123;
    prepared(model, experimentSurface, "saved", day.from + hour, "fixture refresh failed");
    model.db.run("INSERT INTO experiment_call_snapshot VALUES ('saved', ?)", [snapshotThrough]);
    const window = { from: day.from, to: day.from + 45 * 60_000 };
    const covered = read(model, { ...window, to: snapshotThrough });
    const partial = read(model, window);
    expect(partial.cost).toBeNull();
    expect(partial.tools).toMatchObject({
      state: "partial",
      from: "2026-12-26T00:00:00.000Z",
      through: "2026-12-26T00:20:00.123Z",
    });
    expect(partial.tools.state === "partial" && partial.tools.reason).toContain(
      "2026-12-26T00:20:00.123Z"
    );
    expect(covered.tools.state).toBe("costed");
    expect(partial.sources.calls).toMatchObject({
      observedAt: "2026-12-26T01:00:00.000Z",
      reason: "fixture refresh failed",
    });
  });

  test("the item seeks cached and timed call rows by session", () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    workHour(model, measured, day.from + hour);
    prepared(model, experimentSurface, "g", day.to);
    model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);

    const selectedHour = day.from + hour;
    costHour(model, measured, selectedHour, 7);
    toolHour(model, measured, selectedHour);
    for (let i = 0; i < 100; i++) {
      const outside = [measured[0], `outside-${i}`] as const;
      for (let hourStart = day.from; hourStart < day.to; hourStart += hour) {
        costHour(model, outside, hourStart, 31);
        toolHour(model, outside, hourStart);
        model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, '[[3,31]]')", [
          ...outside,
          hourStart,
        ]);
        model.db.run("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, 'bash', '[[3,4,1]]')", [
          ...outside,
          hourStart,
        ]);
      }
    }

    const callTable = /\bexperiment_(?:cost_(?:hours|points)|tool_(?:hours|slices))\b/;
    const sessionSeek =
      /\((?:host=\? AND session_id=\? AND hour|hour=\? AND host=\? AND session_id=\?)/;
    const outsideLookback = /\btemp\.experiment_read_others\b/;
    const plans = new Map<string, string[]>();
    const query = model.db.query.bind(model.db);
    const spy = spyOn(model.db, "query").mockImplementation((sql: string) => {
      if (
        callTable.test(sql) &&
        (/\bFROM ids i\b|\$listed/.test(sql) || outsideLookback.test(sql))
      ) {
        const statement = model.db.prepare<{ detail: string }, []>(`EXPLAIN QUERY PLAN ${sql}`);
        try {
          plans.set(
            sql,
            statement
              .all()
              .map(({ detail }) => detail)
              .filter((detail) => callTable.test(detail))
          );
        } finally {
          statement.finalize();
        }
      }
      return query(sql);
    });
    try {
      const result = read(model, { from: day.from + 1, to: day.to - 1 });
      expect(result.cost?.usd).toBe(7);
      expect(sessionOf(result, "measured")?.tools).toEqual([{ class: "bash", ms: 1000 }]);
    } finally {
      spy.mockRestore();
    }
    const selectedPlans = [...plans]
      .filter(([sql]) => !outsideLookback.test(sql))
      .map(([, plan]) => plan);
    expect(selectedPlans.map((rows) => rows.length)).toEqual([2, 2, 6, 2]);
    expect(selectedPlans.flat().filter((row) => !sessionSeek.test(row))).toEqual([]);
    const outsidePlans = [...plans]
      .filter(([sql]) => outsideLookback.test(sql))
      .map(([, plan]) => plan);
    // The other sessions' cost with its lookback, and their tool time: each a seek by session.
    expect(outsidePlans).toHaveLength(2);
    expect(outsidePlans.flat().filter((row) => !sessionSeek.test(row))).toEqual([]);
    expect(new Set(outsidePlans.flat().map((row) => row.match(callTable)?.[0]))).toEqual(
      new Set([
        "experiment_cost_hours",
        "experiment_cost_points",
        "experiment_tool_hours",
        "experiment_tool_slices",
      ])
    );
  });

  test("the exact call window joins one whole hour with both clipped edges", () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    prepared(model, experimentSurface, "g", day.to);
    model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);

    const middle = day.from + hour;
    const last = middle + hour;
    const edge = 30 * 60_000;
    const from = day.from + edge;
    const to = last + edge;
    costHour(model, measured, day.from, 36);
    costHour(model, measured, middle, 11);
    costHour(model, measured, last, 7, 1);
    toolHour(model, measured, middle);
    model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, ?), (?, ?, ?, ?)", [
      ...measured,
      day.from,
      JSON.stringify([
        [edge - 1, 31],
        [edge, 2],
        [edge + 1, 3],
      ]),
      ...measured,
      last,
      JSON.stringify([
        [edge - 1, 7],
        [edge, null],
      ]),
    ]);
    model.db.run(
      "INSERT INTO experiment_tool_slices VALUES (?, ?, ?, 'lower', ?), (?, ?, ?, 'upper', ?)",
      [
        ...measured,
        day.from,
        JSON.stringify([
          [edge - 2, edge + 3, 1],
          [edge, edge + 2, 1],
        ]),
        ...measured,
        last,
        JSON.stringify([
          [edge - 4, edge + 1, 1],
          [edge, edge + 2, 1],
        ]),
      ]
    );

    const result = read(model, { from, to });
    expect(result.cost).toMatchObject({ usd: 23, unpriced: 0, usdReason: null });
    expect(result.tools).toEqual({
      state: "costed",
      from: iso(from),
      through: iso(to),
      classes: [
        { class: "bash", ms: 1000, calls: 1, byRole: { prover: 1000 } },
        { class: "lower", ms: 5, calls: 1, byRole: { prover: 5 } },
        { class: "upper", ms: 4, calls: 1, byRole: { prover: 4 } },
      ],
    });
  });

  test("comparison periods between millisecond ticks include the correct hour and clip the tool", () => {
    using model = experimentModel();
    model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
    prepared(model, experimentSurface, "g", day.to);
    model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
    const next = day.from + hour;
    model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, ?)", [
      ...measured,
      next,
      "[[0,7],[1,11]]",
    ]);
    model.db.run("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, 'shell', ?)", [
      ...measured,
      next,
      "[[0,2,1]]",
    ]);
    const from = next - 0.25;
    const to = next + 0.25;
    const result = withSelection(model, selection, (selected) =>
      experimentRead.readExperiment(
        model.db,
        {
          ...selected,
          from,
          to,
          bindings: { ...selected.bindings, from, to },
          receipt: {
            ...selected.receipt,
            window: {
              from: "2026-12-26T00:59:59.99975Z",
              to: "2026-12-26T01:00:00.00025Z",
            },
          },
        },
        { project: fixtureProject }
      )
    );
    expect(result.cost).toMatchObject({ usd: 7, unpriced: 0, usdReason: null });
    expect(result.tools).toEqual({
      state: "costed",
      from: "2026-12-26T00:59:59.99975Z",
      through: "2026-12-26T01:00:00.00025Z",
      classes: [{ class: "shell", ms: 0.25, calls: 1, byRole: { prover: 0.25 } }],
    });
  });
});

test.each([
  ["positive half-micro-dollar", 0.0000005, 0.000001, 1n],
  ["one micro-dollar", 0.000001, 0.000001, 1n],
  ["positive precision limit", 2 ** 33, 2 ** 33, null],
] as const)("native item canonical cost for %s", (_case, usd, displayed, micros) => {
  using model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  costHour(model, measured, day.from, usd);

  const result = withSelection(model, selection, (selected) =>
    experimentRead.readExperimentWithCost(model.db, selected, { project: fixtureProject })
  );
  expect(result.canonicalCost.displayed).toBe(displayed);
  expect(result.canonicalCost.micros).toBe(micros);
  const { reason } = result.canonicalCost;
  expect(reasonKind(reason)).toBe(micros === null ? "string" : null);
  expect(result.item.cost).toEqual({
    usd: micros === null ? null : displayed,
    usdReason: reason,
    unpriced: 0,
    uncosted: 0,
  });
});

test("native item canonical cost without a calls read", () => {
  using model = experimentModel();
  const { item, canonicalCost } = withSelection(model, selection, (selected) =>
    experimentRead.readExperimentWithCost(model.db, selected, { project: fixtureProject })
  );
  expect(item.cost).toBeNull();
  if (item.tools.state !== "notRead")
    throw new Error("Expected calls without a read to be unknown.");
  expect(canonicalCost).toEqual({
    displayed: null,
    micros: null,
    reason: item.tools.reason,
  });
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

describe("the agents' work and model cost for each delivered proof", () => {
  const delivered = (
    proofs: number | null,
    reason: string | null = null
  ): Experiment["delivered"] => ({
    rule: "framework-md v13",
    repositories: [{ repo: "acme/linux-exp-one", repositoryId: 4001, runKey: "one-launch-1" }],
    merges: proofs,
    proofs,
    proofChanges: proofs === null ? null : 0,
    unknown: proofs === null ? null : 0,
    reason,
    days: [],
    pulls: [],
    commits: [],
  });

  const known = (value: number) => ({ value, reason: null });
  const unknown = (reason: string) => ({ value: null, reason });
  const knownCost = { micros: 100_000_000n, reason: null };
  const unknownCost = { micros: null, reason: "model cost is not read yet" };

  test("known figures divide the work and the cost by the delivered proofs merged in the window, with both reasons null", () => {
    expect(perProofOf(delivered(4), known(8 * hour), knownCost)).toEqual({
      workMs: 2 * hour,
      workMsReason: null,
      usd: 25,
      usdReason: null,
      proofs: 4,
    });
  });

  test("an unknown cost gives the cost per proof null with the cost's reason, and the work stays known with no reason", () => {
    expect(perProofOf(delivered(4), known(8 * hour), unknownCost)).toEqual({
      workMs: 2 * hour,
      workMsReason: null,
      usd: null,
      usdReason: unknownCost.reason,
      proofs: 4,
    });
  });

  test("unknown work gives the work per proof null with the work's reason, and the cost stays known", () => {
    expect(perProofOf(delivered(4), unknown("no work is recorded"), knownCost)).toEqual({
      workMs: null,
      workMsReason: "no work is recorded",
      usd: 25,
      usdReason: null,
      proofs: 4,
    });
  });

  test("no delivered proof gives both figures null, each with the reason no delivered proof in the window", () => {
    for (const cost of [knownCost, unknownCost]) {
      const result = perProofOf(delivered(0), known(8 * hour), cost);
      expect(result).toMatchObject({ workMs: null, usd: null, proofs: 0 });
      // The Experiment API specifies this reason for a zero divisor.
      expect(result.workMsReason).toBe("no delivered proof in the window");
      expect(result.usdReason).toBe(result.workMsReason);
      expect(result.usdReason).not.toBe(cost.reason);
    }
  });

  test("unknown proofs give both figures null, each with the merges' reason", () => {
    for (const cost of [knownCost, unknownCost])
      expect(
        perProofOf(delivered(null, "the merge facts were never read"), known(8 * hour), cost)
      ).toEqual({
        workMs: null,
        workMsReason: "the merge facts were never read",
        usd: null,
        usdReason: "the merge facts were never read",
        proofs: null,
      });
  });

  test("the work for each proof is whole milliseconds", () => {
    expect(perProofOf(delivered(3), known(10), knownCost).workMs).toBe(3);
  });

  test("the work for each proof is rounded down, not to the nearest millisecond", () => {
    expect([2, 3, 5].map((ms) => perProofOf(delivered(2), known(ms), knownCost).workMs)).toEqual([
      1, 1, 2,
    ]);
  });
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
    prepared(model, experimentSurface, "f", day.from + 12 * hour, "the calls read failed");
    prepared(model, gradesSurface, "f", day.from + 6 * hour, "the grades read failed");
    for (const [index, hours] of [3, 9, 15].entries())
      proofMerged(model, index + 1, day.from + hours * hour);
    const experiment = read(model);
    expect(experiment.sources).toMatchObject({
      calls: { observedAt: iso(day.from + 12 * hour), reason: "the calls read failed" },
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
    expect([experiment.perProof.proofs, experiment.delivered.proofs]).toEqual([3, 3]);
  });

  test("divides the agents' work, not their waiting, by the window's delivered proofs", () => {
    using model = experimentModel();
    removeFixtureRecoveryFailure(model);
    removeFixtureRecoveryFailure(model, unmeasured);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    mergesRead(model);
    proofMerged(model, 1, day.from + 3 * hour);
    proofMerged(model, 2, day.from + 9 * hour);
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
    expect(experiment.perProof).toMatchObject({ workMs: hour, proofs: 2 });
  });

  test("while the merges are unknown, neither figure for each proof is shown, with the merges' reason", () => {
    using model = experimentModel();
    proofMerged(model, 1, day.from + 3 * hour);
    const experiment = read(model);
    expect(experiment.delivered.reason).not.toBeNull();
    expect(experiment.perProof).toEqual({
      workMs: null,
      workMsReason: experiment.delivered.reason,
      usd: null,
      usdReason: experiment.delivered.reason,
      proofs: null,
    });
  });

  test("dates the sessions by the data set's end, the time its data age counts from", () => {
    using model = experimentModel();
    const experiment = read(model);
    expect(experiment.sources.sessions.observedAt).toBe(iso(day.to));
    expect(experiment.receipt.dataThrough).toBe(iso(day.to));
  });

  test("with an experiment of the scope that has no launcher label, merges and costs per proof are unknown, and old grade rows give no grade", () => {
    using model = experimentModel();
    mergesRead(model);
    prepared(model, experimentSurface, "g", day.to);
    prepared(model, gradesSurface, "g", day.to);
    proofMerged(model, 1, day.from + 3 * hour);
    model.db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, registered)
       VALUES ('acme/forest-exp-a', 'run-1', 'c1', ?1, ?1, 80, 1), ('acme/forest-exp-a', 'run-2', 'c2', ?2, ?2, 90, 1)`,
      [day.from - hour, day.from + 4 * hour]
    );
    const alone = read(model);
    expect({ proofs: alone.delivered.proofs, graded: alone.graded }).toEqual({
      proofs: 1,
      graded: { reason: "the selected experiment's scoped grades have not been read" },
    });
    const mixed = read(model, day, ["forest-exp-a", "pine-two"]);
    expect({
      merges: mixed.delivered.merges,
      proofs: mixed.delivered.proofs,
      graded: mixed.graded,
    }).toEqual({
      merges: null,
      proofs: null,
      graded: { reason: "grades are shown for one selected experiment at a time" },
    });
    expect(mixed.perProof).toMatchObject({ workMs: null, usd: null, proofs: null });
    expect(mixed.delivered.reason).toContain("pine-two");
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
    pulls: experiment.delivered.pulls.map((pull) => pull.number).sort(),
    proofs: experiment.delivered.proofs,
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
        proofs: 2,
        grades: ["a-last"],
        added: [9],
      },
      {
        sessions: ["b-root"],
        total: 1,
        pulls: [3],
        proofs: 1,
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

describe("hosts whose calls were not read", () => {
  const readFor = (model: Model, hosts: readonly string[]) => {
    model.db.run("DELETE FROM experiment_read_hosts");
    for (const host of hosts) model.db.run("INSERT INTO experiment_read_hosts VALUES (?)", [host]);
    prepared(model, experimentSurface, "g", day.to);
    return read(model);
  };

  test("members on hosts the calls read lacks: the cost is unknown, tool time is not shown, and a note names each host", () => {
    using model = experimentModel();
    const experiment = readFor(model, []);
    expect([experiment.cost, experiment.tools, experiment.others]).toEqual([
      null,
      { state: "notRead", hosts: ["box-1", "box-2"], reason: expect.any(String) },
      null,
    ]);
    if (experiment.tools.state !== "notRead") throw new Error("Expected an unread calls result.");
    expect(experiment.notes).toContain(experiment.tools.reason);
    expect(experiment.tools.reason).toContain("box-1");
    expect(experiment.tools.reason).toContain("box-2");
  });

  test("members on hosts the calls read holds, with no tool or model row in the window, cost unknown with a reason, never 0; a priced row of $0 for each proves 0", () => {
    using model = experimentModel();
    const absent = readFor(model, ["box-1", "box-2"]);
    for (const member of [measured, noCoverage, unmeasured, uncounted])
      costHour(model, member, day.from + hour, 0);
    const pricedZero = read(model);
    expect(
      [absent, pricedZero].map((experiment) => [
        experiment.tools.state,
        experiment.cost?.usd ?? null,
        reasonKind(experiment.cost?.usdReason),
      ])
    ).toEqual([
      ["costed", null, "string"],
      ["costed", 0, null],
    ]);
  });

  test("unavailable calls blank only the costs in their scope", () => {
    using model = experimentModel();
    mergesRead(model);
    proofMerged(model, 1, day.from + 3 * hour);
    model.db.run(
      "UPDATE experiment_memberships SET role = 'builder' WHERE session_id = 'no-coverage'"
    );
    for (const [member, usd] of [
      [measured, 2],
      [noCoverage, 11],
      [unmeasured, 3],
      [uncounted, 7],
    ] as const) {
      costHour(model, member, day.from + hour, usd);
      recordWaiting(model, member, day.from + hour);
    }
    toolHour(model, measured, day.from + hour);
    workHour(model, measured, day.from + hour);
    const never = read(model);
    const through = day.from + 12 * hour;
    prepared(model, experimentSurface, "g", through);
    const partial = read(model);
    const unreadHost = readFor(model, ["box-1"]);
    const costed = readFor(model, ["box-1", "box-2"]);
    expect([never.tools, partial.tools, unreadHost.tools, costed.tools]).toEqual([
      { state: "notRead", hosts: [], reason: expect.any(String) },
      { state: "partial", from: iso(day.from), through: iso(through), reason: expect.any(String) },
      { state: "notRead", hosts: ["box-2"], reason: expect.any(String) },
      {
        state: "costed",
        from: iso(day.from),
        through: iso(day.to),
        classes: [{ class: "bash", ms: 1000, calls: 1, byRole: { prover: 1000 } }],
      },
    ]);
    expect(costed.cost).toEqual({ usd: 23, usdReason: null, unpriced: 0, uncosted: 0 });
    expect(costed.others).toEqual({
      hosts: ["box-1", "box-2"],
      sessions: 0,
      sessionsReason: null,
      usd: 0,
      usdReason: null,
      tools: [],
      toolsReason: null,
    });
    expect(costed.perProof.usdReason).toBeNull();

    const readings = [never, partial, unreadHost];
    const reasons = readings.map(({ perProof }) => perProof.usdReason ?? "");
    const notices = readings.map(({ notes }) =>
      notes.filter((note) => !costed.notes.includes(note))
    );
    expect(reasons.every((reason) => reason.trim().length > 0)).toBe(true);
    expect(new Set(reasons).size).toBe(3);
    expect(notices).toEqual(readings.map(() => [expect.stringMatching(/\S/)]));
    expect(new Set(notices.flat()).size).toBe(3);
    for (const reading of readings) {
      if (reading.tools.state === "costed") throw new Error("Expected an unread calls result.");
      expect(reading.notes).toContain(reading.tools.reason);
      expect(reading.perProof.usdReason).toBe(reading.tools.reason);
    }
    const bounds = ["26 Dec, 00:00 UTC", "26 Dec, 12:00 UTC"];
    const hosts = ["box-1", "box-2", "box-3"];
    for (const messages of [reasons, notices.map((lines) => lines.join(""))]) {
      expect(messages.map((text) => bounds.filter((bound) => text.includes(bound)))).toEqual([
        [],
        bounds,
        [],
      ]);
      expect(messages.map((text) => hosts.filter((host) => text.includes(host)))).toEqual([
        [],
        [],
        ["box-2"],
      ]);
    }

    for (const [index, experiment] of [...readings, costed].entries()) {
      const usd = index === 3 ? 23 : null;
      const usdReason = experiment.perProof.usdReason;
      expect(experiment.perProof).toEqual({
        proofs: 1,
        usd,
        usdReason,
        workMs: hour,
        workMsReason: null,
      });
      if (index < 3) {
        expect(experiment.cost).toBeNull();
        expect(experiment.others).toBeNull();
      }
      expect(experiment.receipt.window).toEqual({ from: iso(day.from), to: iso(day.to) });
      const toolDaySource = "events.tool_call_days_scoped";
      const withoutToolDay = ({ source }: { source: string }) => source !== toolDaySource;
      expect(experiment.receipt.coverage.filter(withoutToolDay)).toEqual(
        costed.receipt.coverage.filter(withoutToolDay)
      );
      const toolDay = experiment.receipt.coverage.find(({ source }) => source === toolDaySource);
      if (index < 2) {
        expect(toolDay).toBeUndefined();
      } else {
        expect(toolDay).toMatchObject({
          state: "partial",
          through: iso(day.to),
          detail: expect.stringContaining("Tool time may include writes after the cut."),
        });
      }
      const receiptHosts = experiment.receipt.coverage.flatMap(({ host }) => host ?? []);
      expect([...new Set(receiptHosts)].sort()).toEqual(["box-1", "box-2"]);
      const roleUsd = index < 2 ? [null, null, null] : index === 2 ? [null, 11, null] : [5, 11, 7];
      for (const [n, name] of ["prover", "builder", "reviewer"].entries()) {
        const role = roleOf(experiment, name);
        expect(role?.usd).toBe(roleUsd[n] as number | null);
        expect(reasonKind(role?.usdReason)).toBe(roleUsd[n] === null ? "string" : null);
        if (index === 2 && roleUsd[n] === null) {
          expect(role?.usdReason).toContain("box-2");
          expect(role?.usdReason).not.toContain("box-1");
        }
      }
      for (const [member, price] of [
        [measured, 2],
        [noCoverage, 11],
        [unmeasured, 3],
        [uncounted, 7],
      ] as const) {
        const [host, sessionId] = member;
        const memberUsd = index < 2 || (index === 2 && host === "box-2") ? null : price;
        const session = sessionOf(experiment, sessionId);
        expect(session).toMatchObject({
          host,
          sessionId,
          usd: memberUsd,
          tools: index >= 2 && sessionId === measured[1] ? [{ class: "bash", ms: 1000 }] : [],
        });
        expect(reasonKind(session?.usdReason)).toBe(memberUsd === null ? "string" : null);
        if (index === 2 && host === "box-2") {
          expect(session?.usdReason).toContain("box-2");
          expect(session?.usdReason).not.toContain("box-1");
        }
      }
    }
    expect([...readings, costed].map(({ sources }) => sources.calls.observedAt)).toEqual([
      null,
      iso(through),
      iso(day.to),
      iso(day.to),
    ]);
  });

  test("with two unread hosts each role names only its own host", () => {
    using model = experimentModel();
    model.db.run(`UPDATE experiment_memberships SET role = 'builder', experiment_id = 'forest-exp-a',
      evidence = '["experiment_path"]' WHERE session_id = 'elsewhere'`);
    model.db.run(
      "UPDATE experiment_memberships SET role = 'reviewer' WHERE session_id = 'unmeasured'"
    );
    const answer = readFor(model, ["box-1"]);
    for (const [role, own, other] of [
      ["reviewer", "box-2", "box-3"],
      ["builder", "box-3", "box-2"],
    ] as const) {
      const value = roleOf(answer, role);
      expect(value?.usd).toBeNull();
      expect(value?.usdReason).toContain(own);
      expect(value?.usdReason).not.toContain(other);
    }
  });

  test("members on two hosts, one read and one not: the cost is unknown, and the note names only the host not read", () => {
    using model = experimentModel();
    model.db.run("INSERT INTO experiment_cost_hours VALUES ('box-1', 'measured', ?, 12.5, 0)", [
      day.from + 2 * hour,
    ]);
    const experiment = readFor(model, ["box-1"]);
    expect(experiment.cost).toBeNull();
    const named = experiment.notes.filter((line) => /\bbox-\d\b/.test(line));
    expect(named.map((line) => [line.includes("box-2"), line.includes("box-1")])).toEqual([
      [true, false],
    ]);
  });
});

test("the tool-only count follows the sessions that lack a model call, without hiding their tool time", () => {
  using model = experimentModel();
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
  prepared(model, experimentSurface, "g", day.to);
  for (const member of [measured, noCoverage, unmeasured, uncounted])
    recordWaiting(model, member, day.from + hour);
  costHour(model, unmeasured, day.from + hour, 12);
  costHour(model, uncounted, day.from + hour, 0);
  toolHour(model, measured, day.from + hour);
  toolHour(model, noCoverage, day.from + hour);
  const two = read(model);
  costHour(model, noCoverage, day.from + hour, 0);
  const one = read(model);
  costHour(model, measured, day.from + hour, 0);
  const priced = read(model);

  const gaps = [
    [two, [measured, noCoverage]],
    [one, [measured]],
  ] as const;
  for (const [result, affected] of gaps) {
    expect(result.cost).toMatchObject({ usd: null, unpriced: 0, uncosted: affected.length });
    expect(result.perProof).toMatchObject({ proofs: 1, usd: null });
    const prover = roleOf(result, "prover");
    expect(prover?.usd).toBeNull();
    const reason = result.cost?.usdReason ?? "";
    expect(result.perProof.usdReason).toBe(reason);
    const added = result.notes.filter((note) => !priced.notes.includes(note));
    const count = affected.length;
    for (const message of [reason, prover?.usdReason ?? "", ...added]) {
      expect(message).toMatch(standalone(count));
      expect(message).not.toMatch(standalone(count === 1 ? 2 : 1));
    }
    expect(added).toHaveLength(1);

    for (const [host, sessionId] of [measured, noCoverage]) {
      const session = sessionOf(result, sessionId);
      expect(session).toMatchObject({ host, sessionId, tools: [{ class: "bash", ms: 1000 }] });
      if (affected.some(([, id]) => id === sessionId)) {
        expect(session?.usd).toBeNull();
        expect(session?.usdReason).toMatch(/\S/);
      } else {
        expect(session).toMatchObject({ usd: 0, usdReason: null });
      }
    }
    expect(result.tools).toEqual({
      state: "costed",
      from: iso(day.from),
      through: iso(day.to),
      classes: [{ class: "bash", ms: 2000, calls: 2, byRole: { prover: 2000 } }],
    });
    expect(sessionOf(result, unmeasured[1])).toMatchObject({
      host: unmeasured[0],
      usd: 12,
      usdReason: null,
    });
    expect(roleOf(result, "reviewer")).toMatchObject({ usd: 0, usdReason: null });
    expect(sessionOf(result, uncounted[1])).toMatchObject({
      host: uncounted[0],
      usd: 0,
      usdReason: null,
    });
  }
  expect(priced.cost).toEqual({ usd: 12, usdReason: null, unpriced: 0, uncosted: 0 });
  expect(priced.perProof).toMatchObject({ proofs: 1, usd: 12, usdReason: null });
  expect(roleOf(priced, "prover")).toMatchObject({ usd: 12, usdReason: null });
  for (const [host, sessionId] of [measured, noCoverage])
    expect(sessionOf(priced, sessionId)).toMatchObject({
      host,
      sessionId,
      usd: 0,
      usdReason: null,
    });
  expect(priced.tools).toEqual(two.tools);
});

describe("the count, the cost and both figures for each proof over a window's whole hours", () => {
  const window = { from: day.from + 6 * hour, to: day.from + 12 * hour };
  const costRow =
    (start: number, usd: number, unpriced = 0) =>
    (model: Model) =>
      model.db.run("INSERT INTO experiment_cost_hours VALUES ('box-1', 'measured', ?, ?, ?)", [
        start,
        usd,
        unpriced,
      ]);
  const worked = (model: Model, start: number) =>
    model.db.run("INSERT INTO work_hours VALUES ('box-1', 'measured', ?, 'model', ?, ?, 0, NULL)", [
      start,
      workTimeClassification.classifierVersion,
      hour,
    ]);
  const edges = (cost: ((model: Model) => void)[]) => {
    const model = experimentModel();
    removeFixtureRecoveryFailure(model);
    removeFixtureRecoveryFailure(model, unmeasured);
    for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
    mergesRead(model);
    prepared(model, experimentSurface, "g", day.to);
    proofMerged(model, 1, window.from - 1);
    proofMerged(model, 2, window.from + 30_000);
    proofMerged(model, 3, window.to - 30 * 60_000);
    proofMerged(model, 4, window.to);
    for (const start of [window.from - hour, window.from, window.to - hour, window.to])
      worked(model, start);
    for (const member of [noCoverage, unmeasured, uncounted])
      costHour(model, member, window.from, 0);
    for (const add of cost) add(model);
    return model;
  };

  test("merges in the first minute and the last hour count, one just before the window or at its end does not, and the cost is the window's hours alone", () => {
    using model = edges([
      costRow(window.from - hour, 1),
      costRow(window.from, 10),
      costRow(window.to - hour, 100),
      costRow(window.to, 1000),
    ]);
    const experiment = read(model, window);
    expect({
      proofs: experiment.delivered.proofs,
      pulls: experiment.delivered.pulls.map((pull) => pull.number),
      usd: experiment.cost?.usd,
      perProof: [experiment.perProof.proofs, experiment.perProof.usd, experiment.perProof.workMs],
      prover: experiment.roles.find((role) => role.role === "prover")?.usd,
    }).toEqual({
      proofs: 2,
      pulls: [2, 3],
      usd: 110,
      perProof: [2, 55, hour],
      prover: 110,
    });
  });

  test.each([1, 2])(
    "model calls missing prices leave their session, role and window costs unknown (count %i)",
    (unpriced) => {
      using model = edges([costRow(window.from, 10), costRow(window.from + hour, 5)]);
      for (const member of [noCoverage, unmeasured, uncounted])
        recordWaiting(model, member, window.from);
      const priced = read(model, window);
      model.db.run(
        "UPDATE experiment_cost_hours SET unpriced = ? WHERE host = ? AND session_id = ? AND hour = ?",
        [unpriced, ...measured, window.from + hour]
      );
      const experiment = read(model, window);
      const prover = roleOf(experiment, "prover");
      const session = sessionOf(experiment, measured[1]);
      expect(priced.cost).toEqual({ usd: 15, usdReason: null, unpriced: 0, uncosted: 0 });
      expect(priced.perProof).toMatchObject({ proofs: 2, usd: 7.5, usdReason: null, workMs: hour });
      expect(roleOf(priced, "prover")).toMatchObject({ usd: 15, usdReason: null });
      expect(sessionOf(priced, measured[1])).toMatchObject({
        host: measured[0],
        sessionId: measured[1],
        usd: 15,
        usdReason: null,
      });
      const costReason = experiment.cost?.usdReason;
      if (!costReason) throw new Error("Expected a cost reason for the unpriced calls.");
      expect(experiment.cost).toMatchObject({ unpriced, uncosted: 0 });
      expect(experiment.perProof.usdReason).toBe(costReason);
      expect(experiment.delivered.pulls.map(({ number }) => number)).toEqual([2, 3]);
      expect(experiment.perProof.proofs).toBe(2);
      const added = experiment.notes.filter((note) => !priced.notes.includes(note));
      expect(added).toHaveLength(1);
      for (const reason of [costReason, prover?.usdReason, session?.usdReason, ...added]) {
        expect(reason).toMatch(standalone(unpriced));
        expect(reason).not.toMatch(standalone(unpriced === 1 ? 2 : 1));
      }
      model.db.run("DELETE FROM experiment_cost_hours WHERE session_id = 'measured'");
      toolHour(model, measured, window.from);
      const toolOnly = read(model, window);
      expect(toolOnly.cost).toMatchObject({ unpriced: 0, uncosted: 1 });
      expect(toolOnly.cost?.usdReason).not.toBe(costReason);
      for (const [host, sessionId] of [noCoverage, unmeasured, uncounted])
        expect(sessionOf(experiment, sessionId)).toMatchObject({
          host,
          sessionId,
          usd: 0,
          usdReason: null,
        });
      expect(session).toMatchObject({ host: measured[0], sessionId: measured[1] });
      expect({
        usd: experiment.cost?.usd,
        perProof: experiment.perProof.usd,
        prover: prover?.usd,
        session: session?.usd,
        work: experiment.perProof.workMs,
        reasons: [experiment.cost?.usdReason, prover?.usdReason, session?.usdReason].map(
          reasonKind
        ),
        reviewer: [roleOf(experiment, "reviewer")?.usd, roleOf(experiment, "reviewer")?.usdReason],
      }).toEqual({
        usd: null,
        perProof: null,
        prover: null,
        session: null,
        work: hour,
        reasons: ["string", "string", "string"],
        reviewer: [0, null],
      });
    }
  );

  const toolRow = (session: string, start: number, ms: number) => (model: Model) =>
    model.db.run(
      `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls)
       VALUES ('box-1', ?, ?, 'bash', ?, 1)`,
      [session, start, ms]
    );

  test("tool time counts the window's first and last hours and no hour outside them, in the classes, each listed session's classes and the other sessions' classes", () => {
    const hours = [window.from - hour, window.from, window.to - hour, window.to];
    using model = edges([
      costRow(window.from, 10),
      ...hours.map((start, index) => toolRow("measured", start, 10 ** index)),
      ...hours.map((start, index) => toolRow("helper", start, 10 ** index)),
      (model) => tieOutside(model, ["box-1", "helper"]),
    ]);
    const experiment = read(model, window);
    const bash = (tools: readonly { class: string; ms: number }[] | undefined) =>
      tools?.find((tool) => tool.class === "bash")?.ms;
    expect({
      classes: experiment.tools.state === "costed" ? bash(experiment.tools.classes) : null,
      listed: bash(
        experiment.roles
          .find((role) => role.role === "prover")
          ?.top.find((session) => session.sessionId === "measured")?.tools
      ),
      others: bash(experiment.others?.tools),
    }).toEqual({ classes: 110, listed: 110, others: 110 });
  });

  test("a session whose model call falls in the hour before the window, beside its tool calls in the window, is not a session with no model call", () => {
    using model = edges([costRow(window.from - hour, 5), toolRow("measured", window.from, 1000)]);
    const experiment = read(model, window);
    expect([experiment.cost?.uncosted, experiment.cost?.usd]).toEqual([0, 0]);
  });

  test("a session whose only model call is two hours before the window, beside its tool calls in the window, is a session with no model call", () => {
    using model = edges([
      costRow(window.from - 2 * hour, 5),
      toolRow("measured", window.from, 1000),
    ]);
    const experiment = read(model, window);
    expect([experiment.cost?.uncosted, experiment.cost?.usd]).toEqual([1, null]);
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
    proofMerged(model, 1, day.from + 3 * hour);
    return model;
  };
  const workOf = (experiment: Experiment) => ({
    figures: {
      total: experiment.total.parts?.work ?? null,
      prover: roleOf(experiment, "prover")?.parts?.work ?? null,
      reviewer: roleOf(experiment, "reviewer")?.parts?.work ?? null,
      perProof: experiment.perProof.workMs,
      measured: sessionOf(experiment, "measured")?.workMs ?? null,
      uncounted: sessionOf(experiment, "uncounted")?.workMs ?? null,
    },
    reasons: {
      total: reasonKind(experiment.total.workMsReason),
      prover: reasonKind(roleOf(experiment, "prover")?.workMsReason),
      reviewer: reasonKind(roleOf(experiment, "reviewer")?.workMsReason),
      perProof: reasonKind(experiment.perProof.workMsReason),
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
    experiment.perProof.workMsReason,
  ];

  test("failed work recovery makes the kept work unknown without changing model cost", () => {
    using model = workModel();
    intervalsComplete(model);
    prepared(model, experimentSurface, "g", day.to);
    model.db.run(
      "DELETE FROM experiment_memberships WHERE session_id IN ('no-coverage', 'unmeasured')"
    );
    for (const start of [1, 2]) workHour(model, measured, day.from + start * hour);
    for (const start of [1, 2, 3]) workHour(model, uncounted, day.from + start * hour);
    costHour(model, measured, day.from + hour, 2);
    costHour(model, uncounted, day.from + hour, 3);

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
        perProof: 5 * hour,
        measured: 2 * hour,
        uncounted: 3 * hour,
      },
      reasons: {
        total: null,
        prover: null,
        reviewer: null,
        perProof: null,
        measured: null,
        uncounted: null,
      },
    });
    expect(workOf(failed)).toEqual({
      figures: {
        total: null,
        prover: 2 * hour,
        reviewer: null,
        perProof: null,
        measured: 2 * hour,
        uncounted: null,
      },
      reasons: {
        total: "string",
        prover: null,
        reviewer: "string",
        perProof: "string",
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
    const [reason, roleReason, sessionReason, perProofReason] = workReasons(
      failed,
      "reviewer",
      uncounted[1]
    );
    expect(reason).toMatch(standalone(1));
    expect(roleReason).toMatch(standalone(1));
    expect(sessionReason).toMatch(/\S/);
    expect(perProofReason).toBe(reason);
    const costs = [control, failed].map((result) => [
      result.cost?.usd,
      result.cost?.usdReason,
      result.perProof.usd,
      result.perProof.usdReason,
      roleOf(result, "reviewer")?.usd,
      roleOf(result, "reviewer")?.usdReason,
      sessionOf(result, "uncounted")?.usd,
      sessionOf(result, "uncounted")?.usdReason,
    ]);
    expect(costs).toEqual([
      [5, null, 5, null, 3, null, 3, null],
      [5, null, 5, null, 3, null, 3, null],
    ]);

    model.db.run("UPDATE generation SET uncounted_work_generation_id = 'stale'");
    expect(workOf(read(model))).toEqual(workOf(control));
  });

  test("a failed work recovery with no certificate makes the kept work unknown, as one with a certificate does", () => {
    using model = workModel();
    intervalsComplete(model);
    certify(model, noCoverage, day.to);
    prepared(model, experimentSurface, "g", day.to);
    workHour(model, measured, day.from + hour);
    workHour(model, uncounted, day.from + hour);
    for (const [member, usd] of [
      [measured, 2],
      [noCoverage, 0],
      [unmeasured, 0],
      [uncounted, 3],
    ] as const)
      costHour(model, member, day.from + hour, usd);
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
    expect(waiting.perProof).toMatchObject({ workMs: 2 * hour, workMsReason: null });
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
    expect(failed.perProof).toMatchObject({
      workMs: null,
      workMsReason: failed.total.workMsReason,
    });
    expect(sessionOf(failed, unmeasured[1])).toBeUndefined();
    expect(failed.cost).toEqual(waiting.cost);
    expect(failed.perProof.usd).toBe(5);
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
    expect(mixed.perProof.workMsReason).toBe<string | null | undefined>(mixed.total.workMsReason);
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
    expect(control.perProof).toMatchObject({ workMs: 0, workMsReason: null, proofs: 1 });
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
      experiment.perProof.workMs,
    ];
    expect([figures(closed), figures(possiblyOpen), figures(withinCertification)]).toEqual([
      [4 * hour, 3 * hour, 3 * hour, 4 * hour],
      [null, null, null, null],
      [4 * hour, 3 * hour, 3 * hour, 4 * hour],
    ]);
    const [short, shortRole, shortSession, perProof] = workReasons(
      possiblyOpen,
      "prover",
      measured[1]
    );
    expect(short).toMatch(standalone(1));
    expect(shortRole).toMatch(standalone(1));
    expect(shortSession).toMatch(/\S/);
    expect(perProof).toBe(short);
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
        perProof: null,
        measured: null,
        uncounted: 3 * hour,
      },
      reasons: {
        total: "string",
        prover: "string",
        reviewer: null,
        perProof: "string",
        measured: "string",
        uncounted: null,
      },
    });
    expect(experiment.perProof.workMsReason).toBe(experiment.total.workMsReason as string);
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
        perProof: 5 * hour,
        measured: 2 * hour,
        uncounted: 3 * hour,
      },
      reasons: {
        total: null,
        prover: null,
        reviewer: null,
        perProof: null,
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
        perProof: null,
        measured: 2 * hour,
        uncounted: null,
      },
      reasons: {
        total: "string",
        prover: null,
        reviewer: "string",
        perProof: "string",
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

test("the work for each proof is the total work shown over the delivered proofs, rounded down, with two roles", () => {
  using model = experimentModel();
  removeFixtureRecoveryFailure(model);
  removeFixtureRecoveryFailure(model, unmeasured);
  for (const member of [noCoverage, unmeasured]) certify(model, member, day.to);
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
  proofMerged(model, 2, day.from + 9 * hour);
  workHour(model, measured, day.from + 2 * hour, 1);
  workHour(model, uncounted, day.from + 3 * hour, 2);
  const experiment = read(model);
  expect({
    total: experiment.total.parts?.work,
    roles: [roleOf(experiment, "prover")?.parts?.work, roleOf(experiment, "reviewer")?.parts?.work],
    perProof: [experiment.perProof.workMs, experiment.perProof.proofs],
  }).toEqual({ total: 3, roles: [1, 2], perProof: [1, 2] });
});

describe("model cost when calls are missing or unpriced", () => {
  const costedModel = () => {
    const model = experimentModel();
    mergesRead(model);
    proofMerged(model, 1, day.from + 3 * hour);
    prepared(model, experimentSurface, "g", day.to);
    workHour(model, measured, day.from + hour);
    workHour(model, uncounted, day.from + hour);
    costHour(model, noCoverage, day.from + 2 * hour, 1);
    costHour(model, unmeasured, day.from + 2 * hour, 2);
    costHour(model, uncounted, day.from + 4 * hour, 5);
    return model;
  };
  const costsOf = (experiment: Experiment) => ({
    total: [experiment.cost?.usd ?? null, reasonKind(experiment.cost?.usdReason)],
    perProof: [experiment.perProof.usd, reasonKind(experiment.perProof.usdReason)],
    prover: [
      roleOf(experiment, "prover")?.usd ?? null,
      reasonKind(roleOf(experiment, "prover")?.usdReason),
    ],
    reviewer: [
      roleOf(experiment, "reviewer")?.usd ?? null,
      reasonKind(roleOf(experiment, "reviewer")?.usdReason),
    ],
    measured: [
      sessionOf(experiment, "measured")?.usd ?? null,
      reasonKind(sessionOf(experiment, "measured")?.usdReason),
    ],
    uncounted: [
      sessionOf(experiment, "uncounted")?.usd ?? null,
      reasonKind(sessionOf(experiment, "uncounted")?.usdReason),
    ],
  });
  const outsideOf = (experiment: Experiment) => [
    experiment.others?.sessions,
    experiment.others?.usd ?? null,
    reasonKind(experiment.others?.usdReason),
  ];

  test("a member with no tool and no model row in the window makes its own, its role's, the total and the per-proof cost unknown, each with a reason, beside its older rows, and another role stays known", () => {
    using model = costedModel();
    costHour(model, measured, day.from - hour, 3);
    costHour(model, measured, day.from - 5 * hour, 4);
    expect(costsOf(read(model))).toEqual({
      total: [null, "string"],
      perProof: [null, "string"],
      prover: [null, "string"],
      reviewer: [5, null],
      measured: [null, "string"],
      uncounted: [5, null],
    });
  });

  test("its control: the same member with a priced row in the window makes every cost known", () => {
    using model = costedModel();
    costHour(model, measured, day.from + 2 * hour, 10);
    expect(costsOf(read(model))).toEqual({
      total: [18, null],
      perProof: [18, null],
      prover: [13, null],
      reviewer: [5, null],
      measured: [10, null],
      uncounted: [5, null],
    });
  });

  test("a priced row of $0 proves a cost of 0, and with that row removed the cost is unknown", () => {
    using model = costedModel();
    costHour(model, measured, day.from + 2 * hour, 0);
    const proven = read(model);
    model.db.run(
      "DELETE FROM experiment_cost_hours WHERE host = 'box-1' AND session_id = 'measured'"
    );
    const absent = read(model);
    expect(
      [proven, absent].map((experiment) => [
        sessionOf(experiment, "measured")?.usd ?? null,
        experiment.cost?.usd ?? null,
      ])
    ).toEqual([
      [0, 8],
      [null, null],
    ]);
  });

  test("each source of an unknown cost gives the total a reason of its own", () => {
    const reasonWith = (setup: (model: Model) => void) => {
      using model = costedModel();
      setup(model);
      return read(model).cost?.usdReason;
    };
    const reasons = [
      reasonWith((model) => costHour(model, measured, day.from + 2 * hour, 10, 1)),
      reasonWith(() => {}),
      reasonWith((model) => toolHour(model, measured, day.from + 2 * hour)),
      reasonWith((model) => {
        costHour(model, measured, day.from + 2 * hour, 10, 1);
        model.db.run("DELETE FROM experiment_cost_hours WHERE session_id = 'no-coverage'");
      }),
    ];
    expect([reasons.map(reasonKind), new Set(reasons).size]).toEqual([
      ["string", "string", "string", "string"],
      4,
    ]);
  });

  test("while the calls are not read for the window, each role's and each listed session's cost is unknown with a reason", () => {
    using model = experimentModel();
    workHour(model, measured, day.from + hour);
    const experiment = read(model);
    expect({
      roles: experiment.roles.map((role) => [role.usd, reasonKind(role.usdReason)]),
      session: [
        sessionOf(experiment, "measured")?.usd ?? null,
        reasonKind(sessionOf(experiment, "measured")?.usdReason),
      ],
    }).toEqual({
      roles: [
        [null, "string"],
        [null, "string"],
      ],
      session: [null, "string"],
    });
  });

  test("an outside session with an unpriced call, beside one that cost $5, leaves the outside cost unknown with a reason", () => {
    using model = costedModel();
    costHour(model, measured, day.from + 2 * hour, 10);
    for (const session of ["controller", "helper"]) tieOutside(model, ["box-1", session]);
    costHour(model, ["box-1", "controller"], day.from + 2 * hour, 5);
    costHour(model, ["box-1", "helper"], day.from + 3 * hour, 0, 1);
    const unpriced = read(model);
    model.db.run("DELETE FROM experiment_cost_hours WHERE session_id = 'helper'");
    expect([outsideOf(unpriced), outsideOf(read(model))]).toEqual([
      [2, null, "string"],
      [2, 5, null],
    ]);
  });

  test("an outside session with tool calls and no model call in the window or the hour before leaves the outside cost unknown with a reason, and counts as an outside session", () => {
    using model = costedModel();
    costHour(model, measured, day.from + 2 * hour, 10);
    for (const session of ["controller", "tools-only"]) tieOutside(model, ["box-1", session]);
    costHour(model, ["box-1", "controller"], day.from + 2 * hour, 5);
    toolHour(model, ["box-1", "tools-only"], day.from + 2 * hour);
    const missing = read(model);
    costHour(model, ["box-1", "tools-only"], day.from - hour, 1);
    expect([outsideOf(missing), outsideOf(read(model))]).toEqual([
      [2, null, "string"],
      [2, 5, null],
    ]);
  });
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

  test("the record's metrics are the shared cases' six keys, and the answer refuses any other name", () => {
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
    proofMerged(model, 41, day.from + 3 * hour);
    const withoutRecord = read(model);
    recordStored(model, { readings, repository: "fixture-thicket/sparrow-lab" });
    const experiment = read(model);
    expect({
      delivered: experiment.delivered,
      graded: experiment.graded,
      repository: experiment.record.runs[0]?.repository,
    }).toEqual({
      delivered: withoutRecord.delivered,
      graded: withoutRecord.graded,
      repository: "fixture-thicket/sparrow-lab",
    });
    expect(withoutRecord.delivered.proofs).toBe(1);
  });
});

test("a second item read on one connection changes no schema and prepares none of its statements again", () => {
  using model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  workHour(model, measured, day.from + hour);
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  costHour(model, measured, day.from + hour, 7);
  toolHour(model, measured, day.from + hour);
  // The others' read, which builds its own table, runs only for a costed read.
  costHour(model, [measured[0], "outside"], day.from + hour, 31);
  const schema = () =>
    model.db.query<{ schema_version: number }, []>("PRAGMA temp.schema_version").get()
      ?.schema_version;
  // The first read on a connection makes the read's tables; the second and third fill them.
  expect(read(model).cost?.usd).toBe(7);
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
    expect(read(model).cost?.usd).toBe(7);
    const before = schema();
    first = false;
    expect(read(model).cost?.usd).toBe(7);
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
  ).toEqual(["experiment_read_others", "experiment_read_sessions", "experiment_read_shared"]);
  expect(preparedAgain).toEqual([]);
});
