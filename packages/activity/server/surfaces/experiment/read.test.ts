import { describe, expect, test } from "bun:test";
import { workTimeClassification } from "../../../shared/timeline";
import type { Model } from "../../model";
import { experimentScopeSql, iso, withSelection, workNotMeasuredSql } from "../../selection";
import { TimelineRead, workCoverageByHost } from "../timeline/read";
import { type Experiment, experimentSchema, modelCostUnverified, noToolHistory } from "./contract";
import { gradesSurface } from "./grades";
import { mergeFactsSurface } from "./merges";
import * as experimentRead from "./read";
import {
  at,
  caseMetrics,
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
  reasonKind,
  recordStored,
  roleOf,
  sessionOf,
  standalone,
  uncounted,
  unmeasured,
  workHour,
} from "./read.fixture";

const { perProofOf } = experimentRead;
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
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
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
  expect(item.perProof).toMatchObject({
    proofs: 1,
    workMs: 2 * hour,
    usd: null,
    usdReason: modelCostUnverified,
  });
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
  const unknownCost = { micros: null, reason: modelCostUnverified };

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
    prepared(model, gradesSurface, "f", day.from + 6 * hour, "the grades read failed");
    for (const [index, hours] of [3, 9, 15].entries())
      proofMerged(model, index + 1, day.from + hours * hour);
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
    expect([experiment.perProof.proofs, experiment.delivered.proofs]).toEqual([3, 3]);
  });

  test("divides the agents' work, not their waiting, by the window's delivered proofs", () => {
    using model = experimentModel();
    removeFixtureRecoveryFailure(model);
    removeFixtureRecoveryFailure(model, unmeasured);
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
    prepared(model, gradesSurface, "g", day.to);
    proofMerged(model, 1, day.from + 3 * hour);
    model.db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, registered)
       VALUES ('acme/forest-exp-a', 'run-1', 'c1', ?1, ?1, 80, 1), ('acme/forest-exp-a', 'run-2', 'c2', ?2, ?2, 90, 1)`,
      [day.from - hour, day.from + 4 * hour]
    );
    const alone = read(model);
    expect({
      proofs: alone.delivered.proofs,
      functionsAdded: alone.graded.functionsAdded,
      repositories: alone.graded.repositories,
      reason: typeof alone.graded.reason,
    }).toEqual({ proofs: 1, functionsAdded: null, repositories: [], reason: "string" });
    const mixed = read(model, day, ["forest-exp-a", "pine-two"]);
    expect({
      merges: mixed.delivered.merges,
      proofs: mixed.delivered.proofs,
      functionsAdded: mixed.graded.functionsAdded,
    }).toEqual({ merges: null, proofs: null, functionsAdded: null });
    expect(mixed.perProof).toMatchObject({ workMs: null, usd: null, proofs: null });
    expect(mixed.delivered.reason).toContain("pine-two");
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
    mergesRead(model);
    proofMerged(model, 1, window.from - 1);
    proofMerged(model, 2, window.from + 30_000);
    proofMerged(model, 3, window.to - 30 * 60_000);
    proofMerged(model, 4, window.to);
    for (const start of [window.from - hour, window.from, window.to - hour, window.to])
      worked(model, start);
    return model;
  };

  test("merges in the first minute and the last hour count, one just before the window or at its end does not, and the work is the window's hours alone", () => {
    using model = edges();
    const experiment = read(model, window);
    expect({
      proofs: experiment.delivered.proofs,
      pulls: experiment.delivered.pulls.map((pull) => pull.number),
      perProof: [experiment.perProof.proofs, experiment.perProof.usd, experiment.perProof.workMs],
      usdReason: experiment.perProof.usdReason,
    }).toEqual({
      proofs: 2,
      pulls: [2, 3],
      perProof: [2, null, hour],
      usdReason: modelCostUnverified,
    });
  });
});

describe("work certified for only part of a session's time in the window", () => {
  const certify = (model: Model, [host, session]: readonly [string, string], through: number) =>
    model.db.run("INSERT OR REPLACE INTO session_work_coverage VALUES (?, ?, ?)", [
      host,
      session,
      through,
    ]);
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
    const unknownCosts = [
      null,
      modelCostUnverified,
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
    expect(failed.perProof).toMatchObject({ usd: null, usdReason: modelCostUnverified });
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
      "UPDATE experiment_memberships SET experiment_id = 'forest-exp-a' WHERE host = 'box-3'"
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
