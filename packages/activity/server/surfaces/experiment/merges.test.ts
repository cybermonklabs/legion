import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { mergeFactsSurface, mergeMigrations, proofsMergedIn, readMerges } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const hour = 3_600_000;
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const generation = "g2";
const repo = "acme/linux-exp-one";
const repositories = ["linux-exp-one"];

const prepared = (
  db: Database,
  surface: string,
  prepareGeneration: string | null,
  observedAt: number | null,
  {
    reason = null,
    completeFrom = null,
  }: { reason?: string | null; completeFrom?: number | null } = {}
) =>
  db.run("INSERT OR REPLACE INTO surface_preparations VALUES (?, ?, ?, ?, NULL, ?)", [
    surface,
    prepareGeneration,
    observedAt,
    completeFrom,
    reason,
  ]);

function model() {
  const db = new Database(":memory:");
  db.run(`CREATE TABLE surface_preparations (surface TEXT PRIMARY KEY, generation_id TEXT,
    observed_at INTEGER, complete_from INTEGER, failed_at INTEGER, reason TEXT) WITHOUT ROWID, STRICT`);
  db.run(`CREATE TABLE pulls_pull (repo TEXT NOT NULL, number INTEGER NOT NULL, title TEXT,
    merged_at INTEGER, loaded INTEGER NOT NULL DEFAULT 1, PRIMARY KEY (repo, number)) WITHOUT ROWID, STRICT`);
  db.run(`CREATE TABLE pulls_credit (issue_key TEXT NOT NULL, repo TEXT NOT NULL, number INTEGER NOT NULL,
    project TEXT NOT NULL, terminal TEXT, terminal_at INTEGER, PRIMARY KEY (issue_key, repo, number)) WITHOUT ROWID, STRICT`);
  for (const migration of mergeMigrations) db.run(migration.sql);
  prepared(db, "pulls", generation, to);
  return db;
}

const merge = (db: Database, number: number, mergedAt: string | number, pullRepo = repo) =>
  db.run("INSERT INTO pulls_pull (repo, number, title, merged_at) VALUES (?, ?, ?, ?)", [
    pullRepo,
    number,
    `PR ${number}`,
    typeof mergedAt === "number" ? mergedAt : at(mergedAt),
  ]);

const filesRow = (db: Database, number: number, addsProof: boolean, paths: string) =>
  db.run("INSERT INTO experiment_merge_files VALUES (?, ?, ?, ?)", [
    repo,
    number,
    addsProof ? 1 : 0,
    paths,
  ]);

const files = (db: Database, number: number, addsProof: boolean, paths: string[]) =>
  filesRow(db, number, addsProof, JSON.stringify(paths));

const read = (db: Database, names: readonly string[] = repositories) =>
  readMerges(db, names, from, to, generation);

describe("the merges of an experiment's repositories over a window", () => {
  test("with no changed files kept, every merge is unknown and no count is shown", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z");
    merge(db, 2, "2026-12-26T10:00:00Z");
    const { delivered } = read(db);
    expect({
      merges: delivered.merges,
      proofs: delivered.proofs,
      proofChanges: delivered.proofChanges,
      unknown: delivered.unknown,
    }).toEqual({ merges: 2, proofs: null, proofChanges: null, unknown: 2 });
    expect(delivered.reason).not.toBeNull();
    expect(delivered.pulls.map((pull) => [pull.kind, pull.changedPaths])).toEqual([
      ["unknown", null],
      ["unknown", null],
    ]);
    expect(delivered.days).toEqual([
      { day: "2026-12-25T00:00:00.000Z", merges: 1, proofs: null, proofChanges: null },
      { day: "2026-12-26T00:00:00.000Z", merges: 1, proofs: null, proofChanges: null },
    ]);
  });

  test("a merge that adds a proof is a delivered proof, with the paths it changed", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, true, ["kernel/sched/Proof.lean", "kernel/sched/Spec.lean"]);
    const { delivered } = read(db);
    expect(delivered.pulls[0]).toMatchObject({
      repo,
      number: 1,
      kind: "proof",
      changedPaths: ["kernel/sched/Proof.lean", "kernel/sched/Spec.lean"],
    });
    expect({
      proofs: delivered.proofs,
      proofChanges: delivered.proofChanges,
      unknown: delivered.unknown,
      reason: delivered.reason,
    }).toEqual({ proofs: 1, proofChanges: 0, unknown: 0, reason: null });
  });

  test("a merge that changes a proof file and proves nothing new changes a proof", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, false, ["kernel/sched/Proof.lean"]);
    const { delivered } = read(db);
    expect(delivered.pulls[0]?.kind).toBe("proofChange");
    expect({ proofs: delivered.proofs, proofChanges: delivered.proofChanges }).toEqual({
      proofs: 0,
      proofChanges: 1,
    });
  });

  test("a merge that changes no proof file is another change", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, false, ["README.md", "scripts/run.sh"]);
    const { delivered } = read(db);
    expect(delivered.pulls[0]?.kind).toBe("other");
    expect({ proofs: delivered.proofs, proofChanges: delivered.proofChanges }).toEqual({
      proofs: 0,
      proofChanges: 0,
    });
  });

  test("a file whose name only ends in Proof.lean is no function's proof file", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, false, ["kernel/NotProof.lean", "kernel/sched/Proof.lean.bak"]);
    const { delivered } = read(db);
    expect(delivered.pulls[0]?.kind).toBe("other");
  });

  test("merges the pipeline holds no files of leave the counts unknown and say how many", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, true, ["kernel/sched/Proof.lean"]);
    merge(db, 2, "2026-12-25T11:00:00Z");
    merge(db, 3, "2026-12-25T12:00:00Z");
    const { delivered } = read(db);
    expect({
      merges: delivered.merges,
      proofs: delivered.proofs,
      proofChanges: delivered.proofChanges,
      unknown: delivered.unknown,
    }).toEqual({ merges: 3, proofs: null, proofChanges: null, unknown: 2 });
    expect(delivered.reason).toContain("2");
    expect(delivered.pulls.map((pull) => pull.kind)).toEqual(["proof", "unknown", "unknown"]);

    const none = model();
    merge(none, 1, "2026-12-25T10:00:00Z");
    merge(none, 2, "2026-12-25T11:00:00Z");
    expect(read(none).delivered.reason).not.toBe(delivered.reason);
  });

  test("a changed-files row that is not a JSON array of paths is no record of its merge", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    const rows = ["not json", '{"paths": ["kernel/sched/Proof.lean"]}', "[1]", '[""]'];
    rows.forEach((paths, index) => {
      merge(db, index + 1, at("2026-12-25T10:00:00Z") + index * hour);
      filesRow(db, index + 1, true, paths);
    });
    merge(db, 9, "2026-12-26T10:00:00Z");
    files(db, 9, true, ["kernel/sched/Proof.lean"]);
    const { delivered } = read(db);
    expect(
      delivered.pulls.map((pull) => ({
        number: pull.number,
        kind: pull.kind,
        paths: pull.changedPaths,
      }))
    ).toEqual([
      ...rows.map((_, index) => ({ number: index + 1, kind: "unknown" as const, paths: null })),
      { number: 9, kind: "proof", paths: ["kernel/sched/Proof.lean"] },
    ]);
    expect({ unknown: delivered.unknown, proofs: delivered.proofs }).toEqual({
      unknown: rows.length,
      proofs: null,
    });
  });

  test("each UTC day counts its own merges, and a day with an unknown merge shows no count", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, true, ["kernel/sched/Proof.lean"]);
    merge(db, 2, "2026-12-25T20:00:00Z");
    files(db, 2, false, ["kernel/mm/Proof.lean"]);
    merge(db, 3, "2026-12-26T09:00:00Z");
    files(db, 3, false, ["docs/README.md"]);
    merge(db, 4, "2026-12-26T10:00:00Z");
    const { delivered } = read(db);
    expect(delivered.days).toEqual([
      { day: "2026-12-25T00:00:00.000Z", merges: 2, proofs: 1, proofChanges: 1 },
      { day: "2026-12-26T00:00:00.000Z", merges: 2, proofs: null, proofChanges: null },
    ]);
  });

  test("a merge of another repository, or outside the window, is not counted", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, true, ["kernel/sched/Proof.lean"]);
    merge(db, 2, "2026-12-25T11:00:00Z", "acme/linux-exp-two");
    merge(db, 3, "2026-12-24T23:00:00Z");
    merge(db, 4, "2026-12-27T01:00:00Z");
    const { delivered } = read(db);
    expect(delivered.pulls.map((pull) => pull.number)).toEqual([1]);
    expect(delivered.merges).toBe(1);
  });

  test("the rule counts a merge that removes the last sorry of a proof", () => {
    expect(read(model()).delivered.rule).toContain("removes the last `sorry`");
  });
});

const notLoaded = (db: Database, terminal: string | null, terminalAt: number | null) => {
  db.run(
    "INSERT INTO pulls_pull (repo, number, title, merged_at, loaded) VALUES (?, 9, NULL, NULL, 0)",
    [repo]
  );
  db.run("INSERT INTO pulls_credit VALUES ('X-1', ?, 9, 'X', ?, ?)", [repo, terminal, terminalAt]);
};
describe("merges the pull requests do not cover over the whole window", () => {
  const states: {
    state: string;
    uncovered: (db: Database) => readonly string[];
    covered: (db: Database) => readonly string[];
    carries?: string;
  }[] = [
    {
      state: "the experiment names no repository of its own",
      uncovered: () => [],
      covered: () => repositories,
    },
    {
      state: "the pull requests have no preparation",
      uncovered: (db) => {
        db.run("DELETE FROM surface_preparations WHERE surface = 'pulls'");
        return repositories;
      },
      covered: () => repositories,
    },
    {
      state: "the pull requests never kept a write",
      uncovered: (db) => {
        prepared(db, "pulls", null, null, { reason: "its refresh took longer than 60 s" });
        return repositories;
      },
      covered: (db) => {
        prepared(db, "pulls", "g1", to, { reason: "its refresh took longer than 60 s" });
        return repositories;
      },
      carries: "its refresh took longer than 60 s",
    },
    {
      state:
        "a pull request of the repository that its credit says merged in the window is not loaded yet",
      uncovered: (db) => {
        notLoaded(db, "merged", from + hour);
        return repositories;
      },
      covered: (db) => {
        notLoaded(db, null, null);
        return repositories;
      },
      carries: "1",
    },
    {
      state:
        "a pull request of the repository that its credit says merged at an unknown time is not loaded yet",
      uncovered: (db) => {
        notLoaded(db, "merged", null);
        return repositories;
      },
      covered: (db) => {
        notLoaded(db, "merged", to);
        return repositories;
      },
      carries: "1",
    },
    {
      state: "the pull requests were read at the window's start",
      uncovered: (db) => {
        prepared(db, "pulls", "g1", from);
        return repositories;
      },
      covered: (db) => {
        prepared(db, "pulls", "g1", from + 1);
        return repositories;
      },
      carries: new Date(from).toISOString(),
    },
  ];

  function withOneProof() {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, from);
    files(db, 1, true, ["kernel/sched/Proof.lean"]);
    return db;
  }

  for (const { state, uncovered, covered, carries } of states) {
    test(`${state}: every count is unknown, with a reason`, () => {
      const db = withOneProof();
      const { delivered } = read(db, uncovered(db));
      expect({
        merges: delivered.merges,
        proofs: delivered.proofs,
        proofChanges: delivered.proofChanges,
        unknown: delivered.unknown,
        days: delivered.days,
        pulls: delivered.pulls,
      }).toEqual({
        merges: null,
        proofs: null,
        proofChanges: null,
        unknown: 0,
        days: [],
        pulls: [],
      });
      expect(delivered.reason).not.toBeNull();
      if (carries !== undefined) expect(delivered.reason).toContain(carries);
    });

    test(`${state}, its control: a window the pull requests cover has its counts`, () => {
      const db = withOneProof();
      const { delivered } = read(db, covered(db));
      expect({
        merges: delivered.merges,
        proofs: delivered.proofs,
        reason: delivered.reason,
      }).toEqual({ merges: 1, proofs: 1, reason: null });
    });
  }
});

describe("the delivered proofs merged in part of the window", () => {
  function withMerges() {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T09:30:00Z");
    files(db, 1, true, ["kernel/sched/Proof.lean"]);
    merge(db, 2, "2026-12-25T10:00:00Z");
    files(db, 2, true, ["kernel/mm/Proof.lean"]);
    merge(db, 3, "2026-12-25T10:59:59Z");
    files(db, 3, false, ["kernel/fs/Proof.lean"]);
    merge(db, 4, "2026-12-25T11:00:00Z");
    files(db, 4, true, ["kernel/net/Proof.lean"]);
    merge(db, 5, "2026-12-25T12:00:00Z");
    return db;
  }

  test("count the proofs merged from the span's start up to, not at, its end", () => {
    expect(
      proofsMergedIn(read(withMerges()), at("2026-12-25T10:00:00Z"), at("2026-12-25T11:00:00Z"))
    ).toBe(1);
  });

  test("are unknown when a merge in the span has kind unknown, and known outside it", () => {
    const merges = read(withMerges());
    expect(merges.delivered.proofs).toBeNull();
    expect(
      proofsMergedIn(merges, at("2026-12-25T11:00:00Z"), at("2026-12-25T13:00:00Z"))
    ).toBeNull();
    expect(proofsMergedIn(merges, at("2026-12-25T09:00:00Z"), at("2026-12-25T12:00:00Z"))).toBe(3);
  });

  test("are unknown when the window's merges are", () => {
    const db = withMerges();
    db.run("DELETE FROM surface_preparations WHERE surface = 'pulls'");
    const merges = read(db);
    expect(merges.readAt).toBeNull();
    expect(proofsMergedIn(merges, from, to)).toBeNull();
  });

  test("are unknown for a span that ends after the pull requests were read", () => {
    const db = withMerges();
    const observed = at("2026-12-25T11:30:00Z");
    prepared(db, "pulls", "g1", observed);
    const merges = read(db);
    expect(merges.readAt).toBe(observed);
    expect(proofsMergedIn(merges, from, observed + 1)).toBeNull();
    expect(proofsMergedIn(merges, from, observed)).toBe(3);
  });
});

describe("the age of the merges the page shows", () => {
  test("a pull request read of this data set is current", () => {
    const { source } = read(model());
    expect(source).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
  });

  test("a pull request read of an earlier data set shows its own time and reason", () => {
    const db = model();
    const observed = at("2026-12-26T18:00:00Z");
    prepared(db, "pulls", "g1", observed, { reason: "the store refused the read" });
    const { source } = read(db);
    expect(source).toEqual({
      observedAt: new Date(observed).toISOString(),
      reason: "the store refused the read",
    });
  });

  test("with changed files kept, the merges take the older of the two reads", () => {
    const db = model();
    const observed = at("2026-12-26T06:00:00Z");
    prepared(db, mergeFactsSurface, "g1", observed, { reason: "the changed files were not read" });
    merge(db, 1, "2026-12-25T10:00:00Z");
    files(db, 1, true, ["kernel/sched/Proof.lean"]);
    const { source } = read(db);
    expect(source).toEqual({
      observedAt: new Date(observed).toISOString(),
      reason: "the changed files were not read",
    });
  });

  test("merges whose pull requests were never read have no time, even with changed files", () => {
    const db = model();
    db.run("DELETE FROM surface_preparations WHERE surface = 'pulls'");
    prepared(db, mergeFactsSurface, generation, to);
    const { source } = read(db);
    expect(source.observedAt).toBeNull();
    expect(source.reason).not.toBeNull();
  });

  test("a changed-files step that never kept a write leaves the merges' age to the pull requests", () => {
    const db = model();
    prepared(db, mergeFactsSurface, null, null, { reason: "its refresh failed" });
    merge(db, 1, "2026-12-25T10:00:00Z");
    const { source, delivered } = read(db);
    expect(source).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
    expect(delivered.unknown).toBe(1);
  });
});
