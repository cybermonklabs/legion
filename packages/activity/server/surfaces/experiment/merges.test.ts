import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { mergeFactsSurface, mergeMigrations, readMerges, surfaceSource } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const generation = "g2";
const repo = "acme/linux-exp-one";
const repositories = ["linux-exp-one"];

const prepared = (
  db: Database,
  surface: string,
  prepareGeneration: string | null,
  observedAt: number,
  reason: string | null = null
) =>
  db.run("INSERT OR REPLACE INTO surface_preparations VALUES (?, ?, ?, NULL, NULL, ?)", [
    surface,
    prepareGeneration,
    observedAt,
    reason,
  ]);

function model() {
  const db = new Database(":memory:");
  db.run(`CREATE TABLE surface_preparations (surface TEXT PRIMARY KEY, generation_id TEXT,
    observed_at INTEGER, complete_from INTEGER, failed_at INTEGER, reason TEXT) WITHOUT ROWID, STRICT`);
  // The columns of the Pulls surface's table that the merges read uses.
  db.run(`CREATE TABLE pulls_pull (repo TEXT NOT NULL, number INTEGER NOT NULL, title TEXT,
    merged_at INTEGER, PRIMARY KEY (repo, number)) WITHOUT ROWID, STRICT`);
  for (const migration of mergeMigrations) db.run(migration.sql);
  prepared(db, "pulls", generation, to);
  return db;
}

const merge = (db: Database, number: number, mergedAt: string, pullRepo = repo) =>
  db.run("INSERT INTO pulls_pull VALUES (?, ?, ?, ?)", [
    pullRepo,
    number,
    `PR ${number}`,
    at(mergedAt),
  ]);

const files = (db: Database, number: number, addsProof: boolean, paths: string[]) =>
  db.run("INSERT INTO experiment_merge_files VALUES (?, ?, ?, ?)", [
    repo,
    number,
    addsProof ? 1 : 0,
    JSON.stringify(paths),
  ]);

const read = (db: Database) => readMerges(db, repositories, from, to, generation);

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
    expect(delivered.reason).toBe(
      "the store holds no changed files of a merge: the telemetry pipeline does not give them yet"
    );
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
    expect(delivered.reason).toBe("the telemetry pipeline holds no changed files of 2 merges yet");
    expect(delivered.pulls.map((pull) => pull.kind)).toEqual(["proof", "unknown", "unknown"]);
  });

  test("one merge the pipeline holds no files of is named as one merge", () => {
    const db = model();
    prepared(db, mergeFactsSurface, generation, to);
    merge(db, 1, "2026-12-25T10:00:00Z");
    expect(read(db).delivered.reason).toBe(
      "the telemetry pipeline holds no changed files of 1 merge yet"
    );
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
});

describe("the age of the merges the page shows", () => {
  test("a pull request read of this data set is current", () => {
    const { source } = read(model());
    expect(source).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
  });

  test("a pull request read of an earlier data set shows its own time and reason", () => {
    const db = model();
    const observed = at("2026-12-26T18:00:00Z");
    prepared(db, "pulls", "g1", observed, "the store refused the read");
    const { source } = read(db);
    expect(source).toEqual({
      observedAt: new Date(observed).toISOString(),
      reason: "the store refused the read",
    });
  });

  test("with changed files kept, the merges take the older of the two reads", () => {
    const db = model();
    const observed = at("2026-12-26T06:00:00Z");
    prepared(db, mergeFactsSurface, "g1", observed, "the changed files were not read");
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
    expect(source).toEqual({ observedAt: null, reason: "the last refresh did not prepare it" });
  });

  test("a changed-files step that never kept a write leaves the merges' age to the pull requests", () => {
    const db = model();
    prepared(db, mergeFactsSurface, null, at("2026-12-26T06:00:00Z"), "its refresh failed");
    merge(db, 1, "2026-12-25T10:00:00Z");
    const { source, delivered } = read(db);
    expect(source).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
    expect(delivered.unknown).toBe(1);
  });
});

describe("a surface's age beside the numbers it feeds", () => {
  test("a surface read in this data set has no reason", () => {
    expect(
      surfaceSource(
        {
          generation,
          observedAt: to,
          completeFrom: null,
          failedAt: null,
          reason: "an earlier refresh failed",
        },
        generation
      )
    ).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
  });

  test("a surface left behind by the last refresh keeps its own time and reason", () => {
    const observed = at("2026-12-26T12:00:00Z");
    expect(
      surfaceSource(
        {
          generation: "g1",
          observedAt: observed,
          completeFrom: null,
          failedAt: observed,
          reason: "the store was busy",
        },
        generation
      )
    ).toEqual({ observedAt: new Date(observed).toISOString(), reason: "the store was busy" });
  });

  test("a surface the last refresh did not prepare says so", () => {
    expect(
      surfaceSource(
        { generation: "g1", observedAt: to, completeFrom: null, failedAt: null, reason: null },
        generation
      )
    ).toEqual({
      observedAt: new Date(to).toISOString(),
      reason: "the last refresh did not prepare it",
    });
  });

  test("a surface never read has no time", () => {
    expect(surfaceSource(null, generation)).toEqual({
      observedAt: null,
      reason: "the last refresh did not prepare it",
    });
  });
});
