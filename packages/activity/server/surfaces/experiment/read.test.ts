import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { workTimeClassification } from "../../../shared/timeline";
import { type Model, openModel, type SurfacePreparation } from "../../model";
import { iso, withSelection } from "../../selection";
import { migrations as pullsMigrations } from "../pulls/schema";
import type { MergeKind } from "./contract";
import { gradesSurface } from "./grades";
import { migrations } from "./index";
import { mergeFactsSurface, readMerges } from "./merges";
import { costedHours, perProofOf, readExperiment } from "./read";
import { experimentSurface } from "./storage";

const hour = 3_600_000;
const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-26T19:09:00Z");
const to = at("2026-12-27T01:09:00Z");
const window = { from, to };
const kept = (observedAt: number, completeFrom: number | null = null): SurfacePreparation => ({
  generation: "g1",
  observedAt,
  completeFrom,
  failedAt: null,
  reason: null,
});
const readAfter = kept(at("2026-12-27T02:00:00Z"));

function mergesModel(
  pulls: [string, MergeKind][],
  { readAt = to + hour, pending = [] }: { readAt?: number | null; pending?: number[] } = {}
) {
  const db = new Database(":memory:");
  db.run(`CREATE TABLE surface_preparations (surface TEXT PRIMARY KEY, generation_id TEXT,
    observed_at INTEGER, complete_from INTEGER, failed_at INTEGER, reason TEXT) WITHOUT ROWID, STRICT`);
  for (const migration of [...pullsMigrations, ...migrations]) db.run(migration.sql);
  for (const surface of readAt === null ? [mergeFactsSurface] : ["pulls", mergeFactsSurface])
    db.run("INSERT INTO surface_preparations VALUES (?, 'g1', ?, NULL, NULL, NULL)", [
      surface,
      readAt ?? to + hour,
    ]);
  const files: Record<Exclude<MergeKind, "unknown">, [string, number | null, number | null]> = {
    proof: ["F/Proof.lean", 1, 0],
    proofChange: ["F/Proof.lean", 0, 0],
    other: ["README.md", null, null],
  };
  pulls.forEach(([mergedAt, kind], index) => {
    const number = index + 1;
    db.run(
      `INSERT INTO pulls_pull (repo, number, search, state, merged_at, github_state, changed_at, loaded)
       VALUES ('acme/linux-exp-one', ?, '', 'merged', ?, 'merged', 0, 1)`,
      [number, at(mergedAt)]
    );
    if (kind === "unknown") return;
    db.run("INSERT INTO experiment_merge_facts VALUES ('acme/linux-exp-one', ?, ?, ?)", [
      `sha-${number}`,
      number,
      at(mergedAt),
    ]);
    const [path, before, after] = files[kind];
    db.run(
      "INSERT INTO experiment_merge_files VALUES ('acme/linux-exp-one', ?, ?, ?, 'modified', ?, ?)",
      [`sha-${number}`, path, path, before, after]
    );
  });
  pending.forEach((closedAt, index) => {
    const number = 100 + index;
    db.run(
      `INSERT INTO pulls_pull (repo, number, search, state, github_state, changed_at, loaded)
       VALUES ('acme/linux-exp-one', ?, '', 'unknown', 'unknown', 0, 0)`,
      [number]
    );
    db.run("INSERT INTO pulls_credit VALUES ('X-1', 'acme/linux-exp-one', ?, 'X', 'closed', ?)", [
      number,
      closedAt,
    ]);
  });
  return { db, merges: readMerges(db, ["linux-exp-one"], from, to, "g1") };
}

const fourProofTimes = [
  "2026-12-26T19:30:00.000Z",
  "2026-12-26T20:00:00.000Z",
  "2026-12-27T00:59:00.000Z",
  "2026-12-27T01:05:00.000Z",
];
const proofsAt = (times: readonly string[]): [string, MergeKind][] =>
  times.map((time) => [time, "proof"]);

function perProof(
  pulls: [string, MergeKind][],
  workMs: number | null,
  usd: number | null,
  calls: SurfacePreparation | null,
  options: { readAt?: number | null; pending?: number[] } = {}
) {
  const { db, merges } = mergesModel(pulls, options);
  try {
    return perProofOf(db, merges, window, workMs, usd, costedHours(from, to, calls));
  } finally {
    db.close();
  }
}

describe("the hours whose tool time and model cost the page shows", () => {
  test("a window that does not start or end on the hour has the whole hours inside it", () => {
    expect(costedHours(from, to, readAfter)).toEqual({
      state: "costed",
      from: at("2026-12-26T20:00:00Z"),
      to: at("2026-12-27T01:00:00Z"),
      through: at("2026-12-27T01:00:00Z"),
    });
  });

  test("a calls read that stopped inside the window reaches only that read", () => {
    const observed = at("2026-12-26T23:30:00Z");
    expect(costedHours(from, to, kept(observed))).toEqual({
      state: "costed",
      from: at("2026-12-26T20:00:00Z"),
      to,
      through: observed,
    });
  });

  test("calls loaded only from a later time start at the whole hour after it", () => {
    expect(
      costedHours(from, to, kept(at("2026-12-27T02:00:00Z"), at("2026-12-26T21:30:00Z")))
    ).toMatchObject({ state: "costed", from: at("2026-12-26T22:00:00Z") });
  });

  test("calls never read, never kept or read before the first whole hour are not read for the window", () => {
    for (const calls of [
      null,
      { ...readAfter, generation: null },
      kept(at("2026-12-26T19:30:00Z")),
    ])
      expect(costedHours(from, to, calls)).toEqual({ state: "notRead" });
  });

  test("a window with no whole UTC hour, read past its end, has no costed hour", () => {
    const short = { from: at("2026-12-26T19:09:00Z"), to: at("2026-12-26T20:05:00Z") };
    expect(costedHours(short.from, short.to, readAfter)).toEqual({ state: "noWholeHour" });
  });

  test("its control: the same window read inside its last hour has the hour read so far", () => {
    const short = { from: at("2026-12-26T19:09:00Z"), to: at("2026-12-26T20:05:00Z") };
    const observed = at("2026-12-26T20:03:00Z");
    expect(costedHours(short.from, short.to, kept(observed))).toEqual({
      state: "costed",
      from: at("2026-12-26T20:00:00Z"),
      to: short.to,
      through: observed,
    });
  });
});

describe("the agents' work and model cost for each delivered proof", () => {
  const known = { proofsReason: null, costedProofsReason: null };

  test("the work divides by the window's proofs and the cost by the proofs merged in the costed hours", () => {
    expect(perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter)).toEqual({
      workMs: 2 * hour,
      usd: 50,
      proofs: 4,
      costedProofs: 2,
      ...known,
    });
  });

  test("a calls read that stopped inside the window leaves later proofs out of the cost's", () => {
    expect(
      perProof(proofsAt(fourProofTimes), 8 * hour, 100, kept(at("2026-12-26T23:30:00Z")))
    ).toEqual({ workMs: 2 * hour, usd: 100, proofs: 4, costedProofs: 1, ...known });
  });

  test("a pull request read that stopped inside the costed hours leaves both unknown, each with a reason", () => {
    const stopped = perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter, {
      readAt: at("2026-12-27T00:30:00Z"),
    });
    expect(stopped).toMatchObject({ workMs: null, usd: null, proofs: null, costedProofs: null });
    expect(stopped.proofsReason).not.toBeNull();
    expect(stopped.costedProofsReason).not.toBeNull();
  });

  test("a pull request read after the costed hours but before the window's end leaves only the work unknown", () => {
    const stopped = perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter, {
      readAt: at("2026-12-27T01:05:00Z"),
    });
    expect(stopped).toMatchObject({
      workMs: null,
      usd: 50,
      proofs: null,
      costedProofs: 2,
      costedProofsReason: null,
    });
    expect(stopped.proofsReason).not.toBeNull();
  });

  test("a merge of unknown kind outside the costed hours leaves only the work unknown", () => {
    const outside = perProof(
      [
        ["2026-12-26T19:30:00.000Z", "unknown"],
        ["2026-12-26T21:00:00.000Z", "proof"],
      ],
      8 * hour,
      100,
      readAfter
    );
    expect(outside).toMatchObject({ workMs: null, usd: 100, proofs: null, costedProofs: 1 });
    expect(outside.proofsReason).not.toBeNull();
  });

  test("a merge of unknown kind in the costed hours leaves the cost unknown", () => {
    const inside = perProof(
      [
        ["2026-12-26T21:00:00.000Z", "unknown"],
        ["2026-12-26T22:00:00.000Z", "proof"],
      ],
      8 * hour,
      100,
      readAfter
    );
    expect(inside).toMatchObject({ usd: null, costedProofs: null });
    expect(inside.costedProofsReason).not.toBeNull();
  });

  test("a pending pull request that may have merged in the window leaves the work unknown, with a reason", () => {
    const pending = perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter, {
      pending: [at("2026-12-26T19:20:00Z")],
    });
    expect(pending).toMatchObject({ workMs: null, proofs: null, usd: 50, costedProofs: 2 });
    expect(pending.proofsReason).not.toBeNull();
  });

  test("one that may have merged in the costed hours leaves the cost unknown too", () => {
    const pending = perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter, {
      pending: [at("2026-12-26T21:00:00Z")],
    });
    expect(pending).toMatchObject({ workMs: null, usd: null, proofs: null, costedProofs: null });
    expect(pending.costedProofsReason).not.toBeNull();
  });

  test("its control: one the census closed after the window leaves both known", () => {
    expect(perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter, { pending: [to] })).toEqual(
      { workMs: 2 * hour, usd: 50, proofs: 4, costedProofs: 2, ...known }
    );
  });

  test("while the window's merges are unknown, neither is shown and no proof is counted", () => {
    const unknown = perProof(proofsAt(fourProofTimes), 8 * hour, 100, readAfter, {
      readAt: null,
    });
    expect(unknown).toMatchObject({ workMs: null, usd: null, proofs: null, costedProofs: null });
    expect(unknown.proofsReason).not.toBeNull();
  });

  test("with no delivered proof, neither is shown and each counts no proof", () => {
    expect(perProof([["2026-12-26T21:00:00.000Z", "other"]], 8 * hour, 100, readAfter)).toEqual({
      workMs: null,
      usd: null,
      proofs: 0,
      costedProofs: 0,
      ...known,
    });
  });

  test("proofs merged in the window but none in the costed hours count no costed proof", () => {
    expect(perProof(proofsAt(fourProofTimes.slice(0, 1)), 8 * hour, 100, readAfter)).toEqual({
      workMs: 8 * hour,
      usd: null,
      proofs: 1,
      costedProofs: 0,
      ...known,
    });
  });

  test("an unknown cost, or no costed hours, leaves the cost unknown and the work shown", () => {
    expect(perProof(proofsAt(fourProofTimes), 8 * hour, null, readAfter)).toEqual({
      workMs: 2 * hour,
      usd: null,
      proofs: 4,
      costedProofs: 2,
      ...known,
    });
    expect(perProof(proofsAt(fourProofTimes), 8 * hour, 100, null)).toEqual({
      workMs: 2 * hour,
      usd: null,
      proofs: 4,
      costedProofs: null,
      ...known,
    });
  });

  test("unknown agent work leaves the work for each proof unknown", () => {
    expect(perProof(proofsAt(fourProofTimes), null, 100, readAfter)).toMatchObject({
      workMs: null,
      proofs: 4,
    });
  });

  test("the work for each proof is whole milliseconds", () => {
    expect(perProof(proofsAt(fourProofTimes.slice(0, 3)), 10, null, null).workMs).toBe(3);
  });
});

describe("an experiment read of the read model", () => {
  const day = { from: at("2026-12-26T00:00:00Z"), to: at("2026-12-27T00:00:00Z") };

  function experimentModel() {
    const model = openModel(":memory:", [...pullsMigrations, ...migrations]);
    model.db.run(
      `UPDATE generation SET id = 'g', start_at = ?1, end_at = ?2, observed_at = ?2 + 300000,
        published_at = ?2 + 300000, session_spans_generation_id = 'g', work_sums_generation_id = 'g',
        uncounted_work_generation_id = 'g'`,
      [day.from, day.to]
    );
    for (const [experiment, host, session, role] of [
      ["linux-exp-a", "box-1", "measured", "prover"],
      ["linux-exp-a", "box-1", "no-coverage", "prover"],
      ["linux-exp-a", "box-2", "unmeasured", "prover"],
      ["linux-exp-a", "box-2", "uncounted", "reviewer"],
      ["linux-exp-b", "box-3", "elsewhere", "prover"],
    ] as const) {
      model.db.run("INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, ?, ?, NULL, '[]')", [
        experiment,
        host,
        session,
        role,
        day.from,
      ]);
      model.db.run("INSERT INTO session_spans VALUES (?, ?, ?, ?)", [
        host,
        session,
        day.from,
        day.to,
      ]);
    }
    model.db.run(
      "INSERT INTO session_work_coverage VALUES ('box-1', 'measured', ?1), ('box-2', 'uncounted', ?1)",
      [day.to]
    );
    model.db.run(
      "INSERT INTO uncounted_work VALUES ('box-2', 'uncounted', 'recovery_unavailable'), ('box-2', 'unmeasured', 'recovery_unavailable')"
    );
    return model;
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

  function proofMerged(model: Model, number: number, mergedAt: number) {
    model.db.run(
      `INSERT INTO pulls_pull (repo, number, title, search, state, merged_at, github_state, changed_at, loaded)
       VALUES ('acme/linux-exp-a', ?, NULL, '', 'merged', ?, 'merged', 0, 1)`,
      [number, mergedAt]
    );
    model.db.run(
      `INSERT INTO experiment_merge_facts (repo, merge_sha, number, merged_at)
       VALUES ('acme/linux-exp-a', ?, ?, ?)`,
      [`sha-${number}`, number, mergedAt]
    );
    model.db.run(
      `INSERT INTO experiment_merge_files
         (repo, merge_sha, old_path, new_path, status, sorry_before, sorry_after)
       VALUES ('acme/linux-exp-a', ?, 'Proof.lean', 'Proof.lean', 'modified', 1, 0)`,
      [`sha-${number}`]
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
      (selected) => readExperiment(model.db, selected)
    );

  test("counts as not measured only a session with uncounted work and no work coverage", () => {
    const model = experimentModel();
    try {
      const experiment = read(model);
      expect(experiment.total).toMatchObject({ sessions: 4, unmeasured: 1 });
      expect(
        Object.fromEntries(experiment.roles.map((role) => [role.role, role.unmeasured]))
      ).toEqual({ prover: 1, reviewer: 0 });
    } finally {
      model.close();
    }
  });

  test("leaves the sessions not measured unknown while either record is of another generation", () => {
    for (const stamp of ["work_sums_generation_id", "uncounted_work_generation_id"]) {
      const model = experimentModel();
      try {
        model.db.run(`UPDATE generation SET ${stamp} = 'f'`);
        const experiment = read(model);
        expect({ stamp, total: experiment.total.unmeasured }).toEqual({ stamp, total: null });
        expect(experiment.roles.map((role) => role.unmeasured)).toEqual([null, null]);
      } finally {
        model.close();
      }
    }
  });

  test("its coverage names each host of its sessions, and no host of another experiment", () => {
    const model = experimentModel();
    try {
      const { coverage } = read(model).receipt;
      const hosts = [
        ...new Set(coverage.flatMap((item) => (item.host === null ? [] : [item.host]))),
      ];
      expect(hosts.sort()).toEqual(["box-1", "box-2"]);
    } finally {
      model.close();
    }
  });

  test("takes each source's age from its own preparation, and the cost's proofs from the calls'", () => {
    const model = experimentModel();
    try {
      prepared(model, "pulls", "f", day.to + 18 * hour, "the pulls read failed");
      prepared(model, mergeFactsSurface, "g", day.to + 20 * hour);
      prepared(model, experimentSurface, "f", day.from + 12 * hour, "the calls read failed");
      prepared(model, gradesSurface, "f", day.from + 6 * hour, "the grades read failed");
      for (const [index, hours] of [3, 9, 15].entries())
        proofMerged(model, index + 1, day.from + hours * hour);
      const experiment = read(model);
      expect(experiment.sources.calls).toEqual({
        observedAt: iso(day.from + 12 * hour),
        reason: "the calls read failed",
      });
      expect(experiment.sources.grades).toEqual({
        observedAt: iso(day.from + 6 * hour),
        reason: "the grades read failed",
      });
      expect(experiment.sources.merges).toEqual({
        observedAt: iso(day.to + 18 * hour),
        reason: "the pulls read failed",
      });
      expect(experiment.perProof).toMatchObject({ proofs: 3, costedProofs: 2 });
      expect(experiment.perProof.proofs).toBe(experiment.delivered.proofs);
    } finally {
      model.close();
    }
  });

  test("divides the agents' work, not their waiting, by the window's delivered proofs", () => {
    const model = experimentModel();
    try {
      prepared(model, "pulls", "g", day.to);
      prepared(model, mergeFactsSurface, "g", day.to);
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
    } finally {
      model.close();
    }
  });

  test("a pull request not loaded yet is pending beside the counts, and the work for each proof is unknown", () => {
    const model = experimentModel();
    try {
      prepared(model, "pulls", "g", day.to);
      prepared(model, mergeFactsSurface, "g", day.to);
      proofMerged(model, 1, day.from + 3 * hour);
      const known = read(model);
      expect({ pending: known.delivered.pending, proofs: known.perProof.proofs }).toEqual({
        pending: 0,
        proofs: 1,
      });
      model.db.run(
        `INSERT INTO pulls_pull (repo, number, search, state, github_state, changed_at, loaded)
         VALUES ('acme/linux-exp-a', 132, '', 'unknown', 'unknown', 0, 0)`
      );
      const pending = read(model);
      expect({
        proofs: pending.delivered.proofs,
        pending: pending.delivered.pending,
        perProof: pending.perProof.proofs,
      }).toEqual({ proofs: 1, pending: 1, perProof: null });
      expect(pending.perProof.proofsReason).not.toBeNull();
    } finally {
      model.close();
    }
  });

  test("dates the sessions by the data set's end, the time its data age counts from", () => {
    const model = experimentModel();
    try {
      const experiment = read(model);
      expect(experiment.sources.sessions.observedAt).toBe(iso(day.to));
      expect(experiment.receipt.dataThrough).toBe(iso(day.to));
    } finally {
      model.close();
    }
  });

  test("with an experiment of the scope that names no repository, merges, grades and costs per proof are unknown", () => {
    const model = experimentModel();
    try {
      prepared(model, "pulls", "g", day.to);
      prepared(model, mergeFactsSurface, "g", day.to);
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
      expect(mixed.perProof).toMatchObject({
        workMs: null,
        usd: null,
        proofs: null,
        costedProofs: null,
      });
      expect(mixed.delivered.reason).toContain("pine-two");
    } finally {
      model.close();
    }
  });

  test("carries the costed hours' state, and its note, for a window with no whole UTC hour", () => {
    const model = experimentModel();
    try {
      const short = { from: day.from + 9 * 60_000, to: day.from + 65 * 60_000 };
      const never = read(model, short);
      prepared(model, experimentSurface, "g", day.to);
      const shortRead = read(model, short);
      const whole = read(model);
      expect([never.tools.state, shortRead.tools.state, whole.tools.state]).toEqual([
        "notRead",
        "noWholeHour",
        "costed",
      ]);
      const added = shortRead.notes.filter((note) => !never.notes.includes(note));
      expect(added).toHaveLength(1);
      expect(whole.notes).not.toContain(added[0]);
    } finally {
      model.close();
    }
  });

  test("a pull request read before the window's end keeps the counts and leaves the work for each proof unknown, saying when", () => {
    const model = experimentModel();
    try {
      prepared(model, mergeFactsSurface, "g", day.to);
      proofMerged(model, 1, day.from + 3 * hour);
      const stopped = day.from + 12 * hour;
      prepared(model, "pulls", "f", stopped);
      const experiment = read(model);
      expect({
        proofs: experiment.delivered.proofs,
        perProof: experiment.perProof.proofs,
      }).toEqual({ proofs: 1, perProof: null });
      expect(experiment.perProof.proofsReason).toContain(iso(stopped));
    } finally {
      model.close();
    }
  });
});
