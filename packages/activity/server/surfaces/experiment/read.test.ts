import { describe, expect, test } from "bun:test";
import { type Model, openModel, type SurfacePreparation } from "../../model";
import { iso, withSelection } from "../../selection";
import { migrations as pullsMigrations } from "../pulls/schema";
import type { MergeKind } from "./contract";
import { migrations } from "./index";
import type { MergesRead } from "./merges";
import { costedHours, perProofOf, readExperiment } from "./read";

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
      unknown: pulls.filter(([, kind]) => kind === "unknown").length,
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
      { workMs: 2 * hour, usd: 50 }
    );
  });

  test("a calls read that stopped inside the window leaves later proofs out of the cost's", () => {
    const hours = costedHours(from, to, kept(at("2026-12-26T23:30:00Z")));
    expect(perProofOf(fourProofs, window, 8 * hour, 100, hours)).toEqual({
      workMs: 2 * hour,
      usd: 100,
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
    });
  });

  test("a merge of unknown kind in the costed hours leaves the cost unknown", () => {
    const inside = merges([
      ["2026-12-26T21:00:00.000Z", "unknown"],
      ["2026-12-26T22:00:00.000Z", "proof"],
    ]);
    expect(
      perProofOf(inside, window, 8 * hour, 100, costedHours(from, to, readAfter)).usd
    ).toBeNull();
  });

  test("while the window's merges are unknown, neither is shown", () => {
    expect(
      perProofOf(merges([], null), window, 8 * hour, 100, costedHours(from, to, readAfter))
    ).toEqual({ workMs: null, usd: null });
  });

  test("with no delivered proof, neither is shown", () => {
    const none = merges([["2026-12-26T21:00:00.000Z", "other"]]);
    expect(perProofOf(none, window, 8 * hour, 100, costedHours(from, to, readAfter))).toEqual({
      workMs: null,
      usd: null,
    });
  });

  test("an unknown cost, or no costed hours, leaves the cost unknown and the work shown", () => {
    const hours = costedHours(from, to, readAfter);
    expect(perProofOf(fourProofs, window, 8 * hour, null, hours)).toEqual({
      workMs: 2 * hour,
      usd: null,
    });
    expect(perProofOf(fourProofs, window, 8 * hour, 100, null)).toEqual({
      workMs: 2 * hour,
      usd: null,
    });
  });

  test("unknown agent work leaves the work for each proof unknown", () => {
    expect(
      perProofOf(fourProofs, window, null, 100, costedHours(from, to, readAfter)).workMs
    ).toBeNull();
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
      `UPDATE generation SET id = 'g', start_at = ?1, end_at = ?2, observed_at = ?2,
        published_at = ?2, session_spans_generation_id = 'g', work_sums_generation_id = 'g',
        uncounted_work_generation_id = 'g'`,
      [day.from, day.to]
    );
    for (const [session, role] of [
      ["measured", "prover"],
      ["no-coverage", "prover"],
      ["uncounted", "reviewer"],
    ] as const) {
      model.db.run(
        "INSERT INTO experiment_memberships VALUES ('linux-exp-a', 'box-1', ?, NULL, ?, ?, NULL, '[]')",
        [session, role, day.from]
      );
      model.db.run("INSERT INTO session_spans VALUES ('box-1', ?, ?, ?)", [
        session,
        day.from,
        day.to,
      ]);
    }
    model.db.run(
      "INSERT INTO session_work_coverage VALUES ('box-1', 'measured', ?1), ('box-1', 'uncounted', ?1)",
      [day.to]
    );
    model.db.run("INSERT INTO uncounted_work VALUES ('box-1', 'uncounted', 'refused')");
    return model;
  }

  const read = (model: Model) =>
    withSelection(
      model,
      {
        scope: { kind: "experiments", ids: ["linux-exp-a"] },
        window: { from: iso(day.from), to: iso(day.to) },
      },
      (selected) => readExperiment(model.db, selected)
    );

  test("counts the sessions whose work is not measured, in all and by role", () => {
    const model = experimentModel();
    try {
      const experiment = read(model);
      expect(experiment.total).toMatchObject({ sessions: 3, unmeasured: 2 });
      expect(
        Object.fromEntries(experiment.roles.map((role) => [role.role, role.unmeasured]))
      ).toEqual({ prover: 1, reviewer: 1 });
    } finally {
      model.close();
    }
  });

  test("counts no session as not measured by work records of another generation", () => {
    const model = experimentModel();
    try {
      model.db.run(
        "UPDATE generation SET work_sums_generation_id = 'f', uncounted_work_generation_id = 'f'"
      );
      const experiment = read(model);
      expect(experiment.total.unmeasured).toBe(0);
      expect(experiment.roles.map((role) => role.unmeasured)).toEqual([0, 0]);
    } finally {
      model.close();
    }
  });

  test("its coverage names the host of its sessions", () => {
    const model = experimentModel();
    try {
      const { coverage } = read(model).receipt;
      expect(
        coverage
          .filter((item) => item.host === "box-1")
          .map((item) => item.source)
          .sort()
      ).toEqual(["intervals", "transcripts"]);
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
