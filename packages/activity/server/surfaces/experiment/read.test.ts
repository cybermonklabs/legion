import { describe, expect, test } from "bun:test";
import { type Selection, SelectionError } from "../../../shared/contract";
import { workTimeClassification } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { type Model, openModel, type SurfacePreparation } from "../../model";
import { iso, withSelection } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { gradesSurface } from "./grades";
import { migrations, routes } from "./index";
import { mergeFactsSurface } from "./merges";
import {
  costedHours,
  type ExperimentConfiguration,
  perProofOf,
  readExperiment,
  readExperimentList,
} from "./read";
import { withSettings } from "./settings.fixture";
import { experimentSurface } from "./storage";

const hour = 3_600_000;
const at = (isoTime: string) => Date.parse(isoTime);
const configured: ExperimentConfiguration = { owner: "acme", project: "LINUX" };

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
    expect(costedHours(from, to, readAfter, ["legion-vlx"])).toEqual({
      state: "notRead",
      hosts: ["legion-vlx"],
    });
  });

  test("and so it does where the calls read holds part of the window", () => {
    expect(costedHours(from, to, kept(at("2026-12-26T23:30:00Z")), ["legion-vlx"])).toEqual({
      state: "notRead",
      hosts: ["legion-vlx"],
    });
  });

  test("calls never read are not read for the window, named as not read yet rather than by host", () => {
    expect(costedHours(from, to, null, ["legion-vlx"])).toEqual({ state: "notRead", hosts: [] });
  });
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
  const noProof = "no delivered proof in the window";

  test("known figures divide the work and the cost by the delivered proofs merged in the window, with both reasons null", () => {
    expect(perProofOf(delivered(4), known(8 * hour), known(100))).toEqual({
      workMs: 2 * hour,
      workMsReason: null,
      usd: 25,
      usdReason: null,
      proofs: 4,
    });
  });

  test("an unknown cost gives the cost per proof null with the cost's reason, and the work stays known with no reason", () => {
    expect(
      perProofOf(delivered(4), known(8 * hour), unknown("model cost is not read yet"))
    ).toEqual({
      workMs: 2 * hour,
      workMsReason: null,
      usd: null,
      usdReason: "model cost is not read yet",
      proofs: 4,
    });
  });

  test("unknown work gives the work per proof null with the work's reason, and the cost stays known", () => {
    expect(perProofOf(delivered(4), unknown("no work is recorded"), known(100))).toEqual({
      workMs: null,
      workMsReason: "no work is recorded",
      usd: 25,
      usdReason: null,
      proofs: 4,
    });
  });

  test("no delivered proof gives both figures null, each with the reason no delivered proof in the window", () => {
    for (const cost of [known(100), unknown("model cost is not read yet")])
      expect(perProofOf(delivered(0), known(8 * hour), cost)).toEqual({
        workMs: null,
        workMsReason: noProof,
        usd: null,
        usdReason: noProof,
        proofs: 0,
      });
  });

  test("unknown proofs give both figures null, each with the merges' reason", () => {
    for (const cost of [known(100), unknown("model cost is not read yet")])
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
    expect(perProofOf(delivered(3), known(10), known(1)).workMs).toBe(3);
  });
});

const day = { from: at("2026-12-26T00:00:00Z"), to: at("2026-12-27T00:00:00Z") };

function experimentModel(span: { from: number; to: number } = day) {
  const model = openModel(":memory:", migrations);
  model.db.run(
    `UPDATE generation SET id = 'g', start_at = ?1, end_at = ?2, observed_at = ?2 + 300000,
      published_at = ?2 + 300000, session_spans_generation_id = 'g', work_sums_generation_id = 'g',
      uncounted_work_generation_id = 'g'`,
    [span.from, span.to]
  );
  for (const [experiment, host, session, role, evidence] of [
    ["linux-exp-a", "box-1", "measured", "prover", '["experiment_path"]'],
    ["linux-exp-a", "box-1", "no-coverage", "prover", '["experiment_path"]'],
    ["linux-exp-a", "box-2", "unmeasured", "prover", '["experiment_path"]'],
    ["linux-exp-a", "box-2", "uncounted", "reviewer", '["experiment_path"]'],
    ["linux-exp-b", "box-3", "elsewhere", "prover", '["experiment_repository"]'],
  ] as const) {
    model.db.run("INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, ?, ?, NULL, ?)", [
      experiment,
      host,
      session,
      role,
      span.from,
      evidence,
    ]);
    model.db.run("INSERT INTO session_spans VALUES (?, ?, ?, ?)", [
      host,
      session,
      span.from,
      span.to,
    ]);
  }
  model.db.run("INSERT INTO experiment_read_hosts VALUES ('box-1'), ('box-2'), ('box-3')");
  model.db.run(
    "INSERT INTO session_work_coverage VALUES ('box-1', 'measured', ?1), ('box-2', 'uncounted', ?1)",
    [span.to]
  );
  model.db.run(
    "INSERT INTO uncounted_work VALUES ('box-2', 'uncounted', 'recovery_unavailable'), ('box-2', 'unmeasured', 'recovery_unavailable')"
  );
  return Object.assign(model, { [Symbol.dispose]: () => model.close() });
}

const prepared = (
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

const readSince = day.from - 24 * hour;
const segment = JSON.stringify([4001, "acme/linux-exp-a", "1"]);

function mergesRead(model: Model) {
  prepared(model, mergeFactsSurface, "g", day.to + hour);
  model.db.run(
    `INSERT INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
     VALUES ('linux-exp-a', ?1, ?2, 1, 'a-launch-1', 'v1', ?2)`,
    [readSince, day.to + hour]
  );
  model.db.run(
    `INSERT INTO experiment_merge_coverage
       (experiment_id, requested_since, segment, repository_id, repo, registration_version,
        measure, covered_from, covered_until, extended_at, state, reason)
     VALUES ('linux-exp-a', ?1, ?3, 4001, 'acme/linux-exp-a', '1', 'proofs', ?1, ?2, NULL,
       'complete', NULL)`,
    [readSince, day.to + hour, segment]
  );
}

function proofMerged(model: Model, number: number, mergedAt: number) {
  model.db.run(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
        merged_at, attribution, evidence)
     VALUES ('linux-exp-a', ?, ?, ?, 'merge', 4001, 'acme/linux-exp-a', ?, ?, 'matched', 'complete')`,
    [readSince, segment, `sha-${number}`, number, mergedAt]
  );
  model.db.run(
    `INSERT INTO experiment_merge_files
       (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
        sorry_before, sorry_after, complete)
     VALUES ('linux-exp-a', ?, ?, ?, 'merge', 'F/Proof.lean', 'F/Proof.lean', 'modified', 1, 0, 1)`,
    [readSince, segment, `sha-${number}`]
  );
}

const read = (
  model: Model,
  window: { from: number; to: number } = day,
  ids: string[] = ["linux-exp-a"]
) =>
  withSelection(
    model,
    {
      scope: { kind: "experiments", ids },
      window: { from: iso(window.from), to: iso(window.to) },
    },
    (selected) => readExperiment(model.db, selected, configured)
  );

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
    prepared(model, mergeFactsSurface, "g", day.to + 20 * hour);
    prepared(model, experimentSurface, "f", day.from + 12 * hour, "the calls read failed");
    prepared(model, gradesSurface, "f", day.from + 6 * hour, "the grades read failed");
    for (const [index, hours] of [3, 9, 15].entries())
      proofMerged(model, index + 1, day.from + hours * hour);
    const experiment = read(model);
    expect(experiment.sources).toMatchObject({
      calls: { observedAt: iso(day.from + 12 * hour), reason: "the calls read failed" },
      grades: { observedAt: iso(day.from + 6 * hour), reason: "the grades read failed" },
      merges: { observedAt: iso(day.to + 20 * hour), reason: null },
    });
    expect([experiment.perProof.proofs, experiment.delivered.proofs]).toEqual([3, 3]);
  });

  test("divides the agents' work, not their waiting, by the window's delivered proofs", () => {
    using model = experimentModel();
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

  test("with an experiment of the scope that names no repository and has no launcher label, merges, grades and costs per proof are unknown", () => {
    using model = experimentModel();
    mergesRead(model);
    prepared(model, experimentSurface, "g", day.to);
    prepared(model, gradesSurface, "g", day.to);
    proofMerged(model, 1, day.from + 3 * hour);
    model.db.run(
      `INSERT INTO experiment_grades (repo, ci_run, commit_sha, pushed_at, graded_at, functions, registered)
       VALUES ('acme/linux-exp-a', 'run-1', 'c1', ?1, ?1, 80, 1), ('acme/linux-exp-a', 'run-2', 'c2', ?2, ?2, 90, 1)`,
      [day.from - hour, day.from + 4 * hour]
    );
    const alone = read(model);
    expect({
      proofs: alone.delivered.proofs,
      functionsAdded: alone.graded.functionsAdded,
    }).toEqual({ proofs: 1, functionsAdded: 10 });
    const mixed = read(model, day, ["linux-exp-a", "pine-two"]);
    expect({
      merges: mixed.delivered.merges,
      proofs: mixed.delivered.proofs,
      functionsAdded: mixed.graded.functionsAdded,
    }).toEqual({ merges: null, proofs: null, functionsAdded: null });
    expect(mixed.perProof).toMatchObject({ workMs: null, usd: null, proofs: null });
    expect(mixed.delivered.reason).toContain("pine-two");
  });

  test("tool time and model cost are shown only once the calls read holds the whole window, with a note for each other state", () => {
    using model = experimentModel();
    const never = read(model);
    prepared(model, experimentSurface, "g", day.from + 12 * hour);
    const partial = read(model);
    prepared(model, experimentSurface, "g", day.to);
    const whole = read(model);
    expect(
      [never, partial, whole].map((experiment) => [experiment.tools, experiment.cost])
    ).toEqual([
      [{ state: "notRead", hosts: [] }, null],
      [{ state: "partial", from: iso(day.from), through: iso(day.from + 12 * hour) }, null],
      [
        { state: "costed", classes: [] },
        { usd: 0, unpriced: 0, uncosted: 0 },
      ],
    ]);
    const noted = (experiment: Experiment, words: string, ...parts: string[]) =>
      experiment.notes.some((line) => [words, ...parts].every((part) => line.includes(part)));
    expect([
      noted(never, "not read yet"),
      noted(partial, "read only in part", "26 Dec, 00:00 UTC", "26 Dec, 12:00 UTC"),
    ]).toEqual([true, true]);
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
      { state: "notRead", hosts: ["box-1", "box-2"] },
      null,
    ]);
    const note = experiment.notes.find((line) => line.includes("box-1"));
    expect(note).toContain("box-2");
  });

  test("its control: the same members on hosts the calls read holds, with no tool or cost row, cost 0", () => {
    using model = experimentModel();
    const experiment = readFor(model, ["box-1", "box-2"]);
    expect([experiment.cost, experiment.tools]).toEqual([
      { usd: 0, unpriced: 0, uncosted: 0 },
      { state: "costed", classes: [] },
    ]);
  });

  test("while the window's cost is unknown, never read, read in part or with a host not read, its cost per delivered proof is unknown with the cost's reason, and the work per proof stays known", () => {
    using model = experimentModel();
    mergesRead(model);
    proofMerged(model, 1, day.from + 3 * hour);
    model.db.run("INSERT INTO work_hours VALUES ('box-1', 'measured', ?, 'model', ?, ?, 0, NULL)", [
      day.from + hour,
      workTimeClassification.classifierVersion,
      hour,
    ]);
    const never = read(model);
    prepared(model, experimentSurface, "g", day.from + 12 * hour);
    const partial = read(model);
    const unreadHost = readFor(model, ["box-1"]);
    const costed = readFor(model, ["box-1", "box-2"]);
    expect(
      [never, partial, unreadHost, costed].map((experiment) => [
        experiment.cost?.usd ?? null,
        experiment.perProof.proofs,
        experiment.perProof.usd,
        experiment.perProof.workMs,
        experiment.perProof.workMsReason,
      ])
    ).toEqual([
      [null, 1, null, hour, null],
      [null, 1, null, hour, null],
      [null, 1, null, hour, null],
      [0, 1, 0, hour, null],
    ]);
    const reasons = [never, partial, unreadHost, costed].map(
      (experiment) => experiment.perProof.usdReason
    );
    expect(
      [
        ["not read yet"],
        ["read only in part", "26 Dec, 00:00 UTC", "26 Dec, 12:00 UTC"],
        ["a host whose calls were not read", "box-2"],
      ].map((parts, index) => parts.every((part) => reasons[index]?.includes(part)))
    ).toEqual([true, true, true]);
    expect(reasons[3]).toBeNull();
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

describe("the Experiment route's window", () => {
  const handle = (model: Model, window: Selection["window"], ids = ["linux-exp-a"]) =>
    withSettings({ ACTIVITY_EXPERIMENT_REPOSITORY_OWNER: "acme" }, () => {
      const dependencies: Pick<SurfaceDependencies, "model"> = { model };
      const [route] = routes(dependencies as SurfaceDependencies);
      if (!route) throw new Error("the Experiment surface has no route");
      return route.handle({
        selection: { scope: { kind: "experiments", ids }, window },
      } as Parameters<typeof route.handle>[0]) as Experiment;
    });
  const refusal = (run: () => unknown) => {
    try {
      run();
    } catch (error) {
      if (error instanceof SelectionError) return { field: error.field, message: error.message };
      if (error instanceof HttpError)
        return { status: error.status, code: error.code, message: error.message };
      throw error;
    }
    return null;
  };

  test("a fixed window with a bound that is not a whole UTC hour is refused as a bad selection, naming the bound", () => {
    using model = experimentModel();
    const refused = (from: string, to: string) => refusal(() => handle(model, { from, to }));
    expect([
      refused("2026-12-26T00:09:00.000Z", "2026-12-26T06:00:00.000Z"),
      refused("2026-12-26T00:00:00.000Z", "2026-12-26T06:00:30.000Z"),
    ]).toEqual([
      {
        field: "window.from",
        message: expect.stringContaining("each bound a whole UTC hour") as unknown as string,
      },
      {
        field: "window.to",
        message: expect.stringContaining("each bound a whole UTC hour") as unknown as string,
      },
    ]);
  });

  test("its control: a fixed window of whole hours is read as it is", () => {
    using model = experimentModel();
    const window = { from: "2026-12-26T01:00:00.000Z", to: "2026-12-26T06:00:00.000Z" };
    expect(handle(model, window).receipt.window).toEqual(window);
  });

  test("a rolling window's bounds are set down to their whole UTC hours, and the receipt shows them", () => {
    using model = experimentModel({ from: day.from - 24 * hour, to: day.to + 37 * 60_000 });
    expect(handle(model, { hours: 24 }).receipt.window).toEqual({
      from: "2026-12-26T00:00:00.000Z",
      to: "2026-12-27T00:00:00.000Z",
    });
  });

  test("a start the read model's coverage cut is set up to the next whole hour, so no hour before the data counts", () => {
    using model = experimentModel({ from: day.from + 20 * 60_000, to: day.to });
    expect(
      handle(model, { from: "2026-12-25T23:00:00.000Z", to: "2026-12-26T06:00:00.000Z" }).receipt
        .window
    ).toEqual({ from: "2026-12-26T01:00:00.000Z", to: "2026-12-26T06:00:00.000Z" });
  });

  test("an experiment with no launcher label is not refused: its other sections answer, and only its merges read unknown, naming the missing label", () => {
    using model = experimentModel();
    const window = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-26T06:00:00.000Z" };
    const experiment = handle(model, window, ["linux-exp-b"]);
    expect({
      sessions: experiment.total.sessions,
      roles: experiment.roles.map((role) => [role.role, role.sessions]),
      merges: experiment.delivered.merges,
      named: experiment.delivered.reason?.includes("launcher label"),
    }).toEqual({ sessions: 1, roles: [["prover", 1]], merges: null, named: true });
  });

  test("a window that holds no whole UTC hour of the read model is not available", () => {
    using model = experimentModel({ from: day.from + 20 * 60_000, to: day.from + 50 * 60_000 });
    expect(
      refusal(() =>
        handle(model, { from: "2026-12-26T00:00:00.000Z", to: "2026-12-26T01:00:00.000Z" })
      )
    ).toEqual({
      status: 416,
      code: "window_unavailable",
      message:
        "The read model holds no whole UTC hour from 2026-12-26T00:20:00.000Z to 2026-12-26T00:50:00.000Z.",
    });
  });
});

test("one session with tool calls and no model call is counted in the singular in the cost's reason and note", () => {
  using model = experimentModel();
  mergesRead(model);
  proofMerged(model, 1, day.from + 3 * hour);
  prepared(model, experimentSurface, "g", day.to);
  model.db.run(
    "INSERT INTO experiment_tool_hours VALUES ('box-1', 'measured', ?, 'bash', 1000, 1)",
    [day.from + 3 * hour]
  );
  const experiment = read(model);
  const named = (line: string | null) =>
    ["sessions with tool calls and no model call", "1 session"].every((part) =>
      line?.includes(part)
    ) && !line?.includes("1 sessions");
  expect([
    experiment.cost?.usd ?? null,
    named(experiment.perProof.usdReason),
    experiment.notes.some(named),
  ]).toEqual([null, true, true]);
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
    mergesRead(model);
    prepared(model, experimentSurface, "g", day.to);
    proofMerged(model, 1, window.from - 1);
    proofMerged(model, 2, window.from + 30_000);
    proofMerged(model, 3, window.to - 30 * 60_000);
    proofMerged(model, 4, window.to);
    for (const start of [window.from - hour, window.from, window.to - hour, window.to])
      worked(model, start);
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

  test("a model call with no price leaves the cost, its figure for each proof, its role's cost and its session's cost unknown, with a reason naming unpriced calls", () => {
    using model = edges([costRow(window.from, 10), costRow(window.from + hour, 5, 1)]);
    const experiment = read(model, window);
    const prover = experiment.roles.find((role) => role.role === "prover");
    expect({
      usd: experiment.cost?.usd,
      perProof: experiment.perProof.usd,
      reason: experiment.perProof.usdReason?.includes("unpriced calls"),
      prover: prover?.usd,
      session: prover?.top.find((session) => session.sessionId === "measured")?.usd,
      work: experiment.perProof.workMs,
    }).toEqual({
      usd: null,
      perProof: null,
      reason: true,
      prover: null,
      session: null,
      work: hour,
    });
  });

  const toolRow = (session: string, start: number, ms: number) => (model: Model) =>
    model.db.run("INSERT INTO experiment_tool_hours VALUES ('box-1', ?, ?, 'bash', ?, 1)", [
      session,
      start,
      ms,
    ]);

  test("tool time counts the window's first and last hours and no hour outside them, in the classes, each listed session's classes and the other sessions' classes", () => {
    const hours = [window.from - hour, window.from, window.to - hour, window.to];
    using model = edges([
      costRow(window.from, 10),
      ...hours.map((start, index) => toolRow("measured", start, 10 ** index)),
      ...hours.map((start, index) => toolRow("helper", start, 10 ** index)),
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

  test("the read seeks each scoped session's tool and cost hours by the session, and the other sessions' hours by the experiments' members of their hosts, read once", () => {
    using model = edges([costRow(window.from, 10), toolRow("measured", window.from, 1)]);
    const plans: { sql: string; plan: string }[] = [];
    const query = model.db.query.bind(model.db);
    const wrapped = new WeakSet<object>();
    model.db.query = ((sql: string) => {
      const statement = query(sql);
      if (wrapped.has(statement)) return statement;
      wrapped.add(statement);
      for (const method of ["all", "get", "run", "values"] as const) {
        const original = statement[method].bind(statement);
        Object.assign(statement, {
          [method]: (...args: never[]) => {
            const explain = model.db.prepare<{ detail: string }, never[]>(
              `EXPLAIN QUERY PLAN ${sql}`
            );
            const plan = explain
              .all(...args)
              .map(({ detail }) => detail)
              .join("\n");
            explain.finalize();
            plans.push({ sql, plan });
            return original(...args);
          },
        });
      }
      return statement;
    }) as typeof model.db.query;
    read(model, window);
    const hourReads = plans.filter(({ sql }) => /experiment_(tool|cost)_hours/.test(sql));
    const scoped = hourReads.filter(({ sql }) => /\bFROM ids i\b/.test(sql));
    const others = hourReads.filter(({ sql }) =>
      /experiment_memberships|experiment_read_members/.test(sql)
    );
    expect({
      scoped: scoped.map(({ plan }) =>
        /USING PRIMARY KEY \(host=\? AND session_id=\? AND hour/.test(plan)
      ),
      others: others.map(({ plan }) => [
        plan.includes("experiment_memberships"),
        /SEARCH m USING PRIMARY KEY \(host=\? AND session_id=\?\)/.test(plan),
      ]),
    }).toEqual({
      scoped: [true, true, true],
      others: [
        [false, true],
        [false, true],
      ],
    });
  });

  test("a read after one that failed midway and left its temporary tables answers as the first read did, and leaves none of them", () => {
    using model = edges([costRow(window.from, 10), toolRow("measured", window.from, 1)]);
    const first = read(model, window);
    for (const table of [
      "experiment_read_sessions",
      "experiment_read_ids",
      "experiment_read_members",
    ])
      model.db.run(`CREATE TEMP TABLE ${table} (host TEXT, session_id TEXT)`);
    const again = read(model, window);
    const left = model.db
      .query(
        "SELECT name FROM sqlite_temp_master WHERE type = 'table' AND name GLOB 'experiment_read_*'"
      )
      .all();
    expect([again, left]).toEqual([first, []]);
  });
});

test("the experiment list says, for each experiment, whether its ID names a repository of its own for the grades", () => {
  using model = experimentModel();
  model.db.run(
    `INSERT INTO experiment_memberships VALUES ('wren-launch', 'box-3', 'launched', NULL, 'prover', ?, NULL, '["experiment_path"]')`,
    [day.from]
  );
  const list = withSelection(
    model,
    { scope: { kind: "all" }, window: { from: iso(day.from), to: iso(day.to) } },
    (selected) => readExperimentList(model.db, selected)
  );
  expect(list.experiments.map(({ id, repository }) => [id, repository])).toEqual([
    ["linux-exp-a", true],
    ["linux-exp-b", true],
    ["wren-launch", false],
  ]);
});
