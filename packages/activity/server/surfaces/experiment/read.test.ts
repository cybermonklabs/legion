import { describe, expect, test } from "bun:test";
import { type Model, openModel, type SurfacePreparation } from "../../model";
import { iso, withSelection } from "../../selection";
import { migrations as pullsMigrations } from "../pulls/schema";
import type { MergeKind } from "./contract";
import { gradesSurface } from "./grades";
import { migrations } from "./index";
import { type MergesRead, mergeFactsSurface } from "./merges";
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

function merges(pulls: [string, MergeKind][], readAt: number | null = to + hour): MergesRead {
  return {
    delivered: {
      rule: "A merge adds a proof when it raises the number of proved functions.",
      repositories: ["linux-exp-one"],
      merges: readAt === null ? null : pulls.length,
      proofs: null,
      proofChanges: null,
      unknown: readAt === null ? null : pulls.filter(([, kind]) => kind === "unknown").length,
      notLoaded: readAt === null ? null : 0,
      reason: null,
      days: [],
      pulls: pulls.map(([mergedAt, kind], index) => ({
        repo: "acme/linux-exp-one",
        number: index + 1,
        title: null,
        mergedAt,
        kind,
        changedPaths: null,
      })),
    },
    source: { observedAt: readAt === null ? null : iso(readAt), reason: null },
    readAt,
  };
}

const fourProofTimes = [
  "2026-12-26T19:30:00.000Z",
  "2026-12-26T20:00:00.000Z",
  "2026-12-27T00:59:00.000Z",
  "2026-12-27T01:05:00.000Z",
];
const fourProofs = merges(fourProofTimes.map((time) => [time, "proof"]));

describe("the hours whose tool time and model cost the page shows", () => {
  test("a window that does not start or end on the hour has the whole hours inside it", () => {
    expect(costedHours(from, to, readAfter)).toEqual({
      from: at("2026-12-26T20:00:00Z"),
      to: at("2026-12-27T01:00:00Z"),
      through: at("2026-12-27T01:00:00Z"),
    });
  });

  test("a calls read that stopped inside the window reaches only that read", () => {
    const observed = at("2026-12-26T23:30:00Z");
    const hours = costedHours(from, to, kept(observed));
    expect(hours).toMatchObject({ from: at("2026-12-26T20:00:00Z"), through: observed });
    expect(hours?.through).toBeLessThan(hours?.to ?? Number.NaN);
  });

  test("calls loaded only from a later time start at the whole hour after it", () => {
    expect(
      costedHours(from, to, kept(at("2026-12-27T02:00:00Z"), at("2026-12-26T21:30:00Z")))
    ).toMatchObject({ from: at("2026-12-26T22:00:00Z") });
  });

  test("calls never read, never kept or read before the first whole hour have no hours", () => {
    expect(costedHours(from, to, null)).toBeNull();
    expect(costedHours(from, to, { ...readAfter, generation: null })).toBeNull();
    expect(costedHours(from, to, kept(at("2026-12-26T19:30:00Z")))).toBeNull();
  });
});

describe("the agents' work and model cost for each delivered proof", () => {
  test("the cost divides the costed hours' cost by the proofs merged in those hours", () => {
    expect(perProofOf(fourProofs, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual(
      { workMs: 2 * hour, usd: 50, proofs: 4, costedProofs: 2 }
    );
  });

  test("a calls read that stopped inside the window leaves later proofs out of the cost's", () => {
    const hours = costedHours(from, to, kept(at("2026-12-26T23:30:00Z")));
    expect(perProofOf(fourProofs, window, 8 * hour, 100, hours)).toEqual({
      workMs: 2 * hour,
      usd: 100,
      proofs: 4,
      costedProofs: 1,
    });
  });

  test("a pull request read that stopped inside the costed hours leaves both unknown", () => {
    const stopped = merges(
      fourProofTimes.map((time) => [time, "proof"]),
      at("2026-12-27T00:30:00Z")
    );
    expect(perProofOf(stopped, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: null,
      usd: null,
      proofs: null,
      costedProofs: null,
    });
  });

  test("a pull request read after the costed hours but before the window's end leaves only the work unknown", () => {
    const stopped = merges(
      fourProofTimes.map((time) => [time, "proof"]),
      at("2026-12-27T01:05:00Z")
    );
    expect(perProofOf(stopped, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: null,
      usd: 50,
      proofs: null,
      costedProofs: 2,
    });
  });

  test("a merge of unknown kind outside the costed hours leaves only the work unknown", () => {
    const outside = merges([
      ["2026-12-26T19:30:00.000Z", "unknown"],
      ["2026-12-26T21:00:00.000Z", "proof"],
    ]);
    expect(perProofOf(outside, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: null,
      usd: 100,
      proofs: null,
      costedProofs: 1,
    });
  });

  test("a merge of unknown kind in the costed hours leaves the cost unknown", () => {
    const inside = merges([
      ["2026-12-26T21:00:00.000Z", "unknown"],
      ["2026-12-26T22:00:00.000Z", "proof"],
    ]);
    expect(perProofOf(inside, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: null,
      usd: null,
      proofs: null,
      costedProofs: null,
    });
  });

  test("while the window's merges are unknown, neither is shown and no proof is counted", () => {
    expect(
      perProofOf(merges([], null), window, 8 * hour, 100, costedHours(from, to, readAfter))
    ).toEqual({ workMs: null, usd: null, proofs: null, costedProofs: null });
  });

  test("with no delivered proof, neither is shown and each counts no proof", () => {
    const none = merges([["2026-12-26T21:00:00.000Z", "other"]]);
    expect(perProofOf(none, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: null,
      usd: null,
      proofs: 0,
      costedProofs: 0,
    });
  });

  test("proofs merged in the window but none in the costed hours count no costed proof", () => {
    const early = merges([["2026-12-26T19:30:00.000Z", "proof"]]);
    expect(perProofOf(early, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: 8 * hour,
      usd: null,
      proofs: 1,
      costedProofs: 0,
    });
  });

  test("an unknown cost, or no costed hours, leaves the cost unknown and the work shown", () => {
    const hours = costedHours(from, to, readAfter);
    expect(perProofOf(fourProofs, window, 8 * hour, null, hours)).toEqual({
      workMs: 2 * hour,
      usd: null,
      proofs: 4,
      costedProofs: 2,
    });
    expect(perProofOf(fourProofs, window, 8 * hour, 100, null)).toEqual({
      workMs: 2 * hour,
      usd: null,
      proofs: 4,
      costedProofs: null,
    });
  });

  test("unknown agent work leaves the work for each proof unknown", () => {
    expect(
      perProofOf(fourProofs, window, null, 100, costedHours(from, to, readAfter))
    ).toMatchObject({ workMs: null, proofs: 4 });
  });

  test("the work for each proof is whole milliseconds", () => {
    const three = merges(fourProofTimes.slice(0, 3).map((time) => [time, "proof"]));
    expect(perProofOf(three, window, 10, null, null).workMs).toBe(3);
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
      prepared(model, "pulls", "g", day.to);
      prepared(model, mergeFactsSurface, "g", day.to);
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
      expect(experiment.perProof).toMatchObject({ proofs: 3, costedProofs: 2 });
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
        perProof: mixed.perProof,
      }).toEqual({
        merges: null,
        proofs: null,
        functionsAdded: null,
        perProof: { workMs: null, usd: null, proofs: null, costedProofs: null },
      });
      expect(mixed.delivered.reason).toContain("pine-two");
    } finally {
      model.close();
    }
  });

  test("a window with no whole UTC hour says so, not that the calls were not read", () => {
    const model = experimentModel();
    try {
      const short = { from: day.from + 9 * 60_000, to: day.from + 65 * 60_000 };
      const never = read(model, short).notes;
      prepared(model, experimentSurface, "g", day.to);
      const kept = read(model, short).notes;
      const added = kept.filter((note) => !never.includes(note));
      expect(added).toHaveLength(1);
      expect(read(model).notes).not.toContain(added[0]);
    } finally {
      model.close();
    }
  });

  test("says when the pull requests were read before the window's end", () => {
    const model = experimentModel();
    try {
      const pullsRead = (observedAt: number) => {
        model.db.run(
          "INSERT OR REPLACE INTO surface_preparations VALUES ('pulls', ?, ?, NULL, NULL, NULL)",
          [observedAt === day.to ? "g" : "f", observedAt]
        );
        return read(model).notes;
      };
      const stopped = day.from + 12 * hour;
      const covered = pullsRead(day.to);
      const notes = pullsRead(stopped);
      expect(notes.filter((note) => !covered.includes(note))).toEqual([
        expect.stringContaining(iso(stopped)),
      ]);
    } finally {
      model.close();
    }
  });
});
