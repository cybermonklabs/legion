import { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { migrations as pullsMigrations } from "../pulls/schema";
import type { MergeKind } from "./contract";
import { mergeFactsSurface, mergeMigrations, proofsMergedIn, readMerges } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const generation = "g2";
const repo = "acme/linux-exp-one";
const experiments = ["linux-exp-one"];
const word = (value: number) => new RegExp(`\\b${value}\\b`);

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
  for (const migration of [...pullsMigrations, ...mergeMigrations]) db.run(migration.sql);
  prepared(db, "pulls", generation, to);
  return db;
}

const pull = (
  db: Database,
  number: number,
  mergedAt: string | number | null,
  {
    pullRepo = repo,
    loaded = 1,
    behind = false,
    closedAt = null,
  }: { pullRepo?: string; loaded?: number; behind?: boolean; closedAt?: number | null } = {}
) => {
  db.run(
    `INSERT INTO pulls_pull (repo, number, title, search, state, merged_at, github_state, changed_at, loaded)
     VALUES (?, ?, ?, '', ?, ?, ?, 0, ?)`,
    [
      pullRepo,
      number,
      `PR ${number}`,
      mergedAt === null ? "open" : "merged",
      typeof mergedAt === "string" ? at(mergedAt) : mergedAt,
      mergedAt === null ? "open" : "merged",
      loaded,
    ]
  );
  if (closedAt !== null)
    db.run("INSERT INTO pulls_credit VALUES (?, ?, ?, 'X', 'closed', ?)", [
      `X-${number}`,
      pullRepo,
      number,
      closedAt,
    ]);
  if (behind) db.run("INSERT INTO pulls_behind VALUES (?, ?, 0)", [pullRepo, number]);
};

const merge = (db: Database, number: number, mergedAt: string | number, pullRepo = repo) =>
  pull(db, number, mergedAt, { pullRepo });

interface File {
  oldPath: string | null;
  newPath: string | null;
  status: string;
  before: number | null;
  after: number | null;
}
const modified = (path: string, before: number | null, after: number | null): File => ({
  oldPath: path,
  newPath: path,
  status: "modified",
  before,
  after,
});
const added = (path: string, after: number | null): File => ({
  oldPath: null,
  newPath: path,
  status: "added",
  before: null,
  after,
});
const removed = (path: string, before: number | null): File => ({
  oldPath: path,
  newPath: null,
  status: "removed",
  before,
  after: null,
});
const moved =
  (status: "renamed" | "copied" | "unchanged") =>
  (oldPath: string, newPath: string, before: number | null, after: number | null): File => ({
    oldPath,
    newPath,
    status,
    before,
    after,
  });
const renamed = moved("renamed");
const copied = moved("copied");
const unchanged = (path: string, before: number, after: number) =>
  moved("unchanged")(path, path, before, after);

function facts(
  db: Database,
  number: number | null,
  files: readonly File[],
  { sha = `sha-${number}`, mergedAt = from }: { sha?: string; mergedAt?: number | null } = {}
) {
  db.run(
    "INSERT OR REPLACE INTO experiment_merge_facts (repo, merge_sha, number, merged_at) VALUES (?, ?, ?, ?)",
    [repo, sha, number, mergedAt]
  );
  db.run("DELETE FROM experiment_merge_files WHERE repo = ? AND merge_sha = ?", [repo, sha]);
  for (const file of files)
    db.run(
      `INSERT INTO experiment_merge_files
         (repo, merge_sha, old_path, new_path, status, sorry_before, sorry_after)
       VALUES (?, ?, ?, ?, ?, ?, ?)`,
      [repo, sha, file.oldPath, file.newPath, file.status, file.before, file.after]
    );
}

const read = (db: Database, names: readonly string[] = experiments) =>
  readMerges(db, names, from, to, generation);

function withFacts() {
  const db = model();
  prepared(db, mergeFactsSurface, generation, to);
  return db;
}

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

  const rule: { from: string; files: File[]; kind: MergeKind }[] = [
    {
      from: "spec §3, rename of a proof file, same content: changes a proof",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, 1)],
      kind: "proofChange",
    },
    {
      from: "spec §3, rename with edits: adds a proof if the count falls from the old path's count to the new path's",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, 0)],
      kind: "proof",
    },
    {
      from: "spec §3, rename with edits: otherwise changes a proof",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, 2)],
      kind: "proofChange",
    },
    {
      from: "spec §3, deleted proof file: changes a proof, never adds one",
      files: [removed("Linux/a/F/Proof.lean", 1)],
      kind: "proofChange",
    },
    {
      from: "spec §3, new proof file with no placeholder: adds a proof",
      files: [added("Linux/a/F/Proof.lean", 0)],
      kind: "proof",
    },
    {
      from: "spec §3, new proof file with placeholders: changes a proof",
      files: [added("Linux/a/F/Proof.lean", 2)],
      kind: "proofChange",
    },
    {
      from: "spec §3, placeholder count rises: changes a proof",
      files: [modified("Linux/a/F/Proof.lean", 1, 2)],
      kind: "proofChange",
    },
    {
      from: "spec §3, placeholder count rises, unless another proof file's count falls in the same merge (then it adds a proof)",
      files: [modified("Linux/a/F/Proof.lean", 1, 2), modified("Linux/a/G/Proof.lean", 1, 0)],
      kind: "proof",
    },
    {
      from: "spec §3, merge that touches only comments in a proof file: changes a proof",
      files: [modified("Linux/a/F/Proof.lean", 1, 1)],
      kind: "proofChange",
    },
    {
      from: "spec §3, count falls: adds a proof, once per merge, however many files (#113)",
      files: ["A", "B", "C", "D", "E"].map((name) =>
        modified(`Linux/lib/${name}/Proof.lean`, 1, 0)
      ),
      kind: "proof",
    },
    {
      from: "spec §3, proof file changed, count unchanged: changes a proof (#94)",
      files: [modified("Linux/a/F/Proof.lean", 0, 0)],
      kind: "proofChange",
    },
    {
      from: "spec §3, a proof file's count is missing: unknown, incomplete evidence (#101)",
      files: [modified("Linux/lib/tally/Count/Proof.lean", 1, null)],
      kind: "unknown",
    },
    {
      from: "spec §1, a Spec.lean, Link.lean or helper file does not count",
      files: [
        modified("Linux/a/F/Spec.lean", 1, 0),
        modified("Linux/a/F/Link.lean", 1, 0),
        modified("Linux/a/F/FactsF.lean", 1, 0),
      ],
      kind: "other",
    },
    {
      from: "spec §1, a file whose whole name is Proof.lean",
      files: [modified("Linux/a/NotProof.lean", 2, 0), added("Linux/a/F/Proof.lean.bak", 0)],
      kind: "other",
    },
    {
      from: "LINUX-2194, exact basename Proof.lean, except LinuxProof/**",
      files: [modified("LinuxProof/T/Proof.lean", 1, 0)],
      kind: "other",
    },
    {
      from: "LINUX-2194, except LinuxProof/**: a LinuxProof file needs no count",
      files: [modified("LinuxProof/T/Proof.lean", null, null)],
      kind: "other",
    },
    {
      from: "LINUX-2194, pair old and new paths before filtering: a rename away from a proof path touches a proof file",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/a/F/Old.lean", 0, 0)],
      kind: "proofChange",
    },
    {
      from: "LINUX-2194, pair old and new paths before filtering: a rename away needs no count on its new path",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/a/F/Old.lean", 1, null)],
      kind: "proofChange",
    },
    {
      from: "LINUX-2194, pair old and new paths before filtering: a file renamed to Proof.lean is a new proof file with zero placeholders",
      files: [renamed("Linux/a/F/Draft.lean", "Linux/a/F/Proof.lean", null, 0)],
      kind: "proof",
    },
    {
      from: "spec §3, new proof file with no placeholder: a copy to a new Proof.lean path with none adds a proof, whatever its source's count",
      files: [copied("Linux/a/F/Proof.lean", "Linux/a/G/Proof.lean", 0, 0)],
      kind: "proof",
    },
    {
      from: "spec §3, new proof file with placeholders: a copy to a new Proof.lean path with some changes a proof",
      files: [copied("Linux/a/F/Proof.lean", "Linux/a/G/Proof.lean", 2, 2)],
      kind: "proofChange",
    },
    {
      from: "LINUX-2194, missing input is not zero: a deleted proof file with no count",
      files: [removed("Linux/a/F/Proof.lean", null)],
      kind: "unknown",
    },
    {
      from: "LINUX-2194, a complete diff with no proof path is distinct from missing evidence",
      files: [modified("README.md", null, null), added("scripts/run.sh", null)],
      kind: "other",
    },
    {
      from: "LINUX-2194, missing input is not zero: a facts row with no file rows",
      files: [],
      kind: "unknown",
    },
  ];
  for (const { from: clause, files, kind } of rule)
    test(`${clause}: kind ${kind}`, () => {
      const db = withFacts();
      merge(db, 1, "2026-12-25T10:00:00Z");
      facts(db, 1, files);
      expect(read(db).delivered.pulls.map((pull) => pull.kind)).toEqual([kind]);
    });

  test("a file whose status says unchanged but whose count falls is not a proof", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [unchanged("Linux/a/F/Proof.lean", 1, 0)]);
    expect(read(db).delivered.pulls[0]?.kind).not.toBe("proof");
  });

  test("its control: the same file modified with a falling count is a proof", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified("Linux/a/F/Proof.lean", 1, 0)]);
    expect(read(db).delivered.pulls[0]?.kind).toBe("proof");
  });

  test("a merge with no facts row has kind unknown, beside a merge with facts", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z");
    expect(read(db).delivered.pulls.map((pull) => pull.kind)).toEqual(["proof", "unknown"]);
  });

  test("a delivered proof counts once, however many proof files it lowers", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [
      modified("kernel/sched/Proof.lean", 1, 0),
      modified("kernel/mm/Proof.lean", 2, 0),
      modified("kernel/fs/Proof.lean", 0, 1),
    ]);
    const { delivered } = read(db);
    expect({
      merges: delivered.merges,
      proofs: delivered.proofs,
      proofChanges: delivered.proofChanges,
      unknown: delivered.unknown,
      reason: delivered.reason,
    }).toEqual({ merges: 1, proofs: 1, proofChanges: 0, unknown: 0, reason: null });
  });

  test("a merge lists the paths it changed, the old path of a removed file", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [
      renamed("kernel/old/Proof.lean", "kernel/sched/Proof.lean", 1, 0),
      removed("kernel/gone/Proof.lean", 0),
      added("kernel/sched/Spec.lean", null),
    ]);
    expect(read(db).delivered.pulls[0]?.changedPaths).toEqual([
      "kernel/gone/Proof.lean",
      "kernel/sched/Proof.lean",
      "kernel/sched/Spec.lean",
    ]);
  });

  test("merges whose evidence is not complete leave the counts unknown", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z");
    merge(db, 3, "2026-12-25T12:00:00Z");
    facts(db, 3, [modified("kernel/mm/Proof.lean", 1, null)]);
    const { delivered } = read(db);
    expect({
      merges: delivered.merges,
      proofs: delivered.proofs,
      proofChanges: delivered.proofChanges,
      unknown: delivered.unknown,
    }).toEqual({ merges: 3, proofs: null, proofChanges: null, unknown: 2 });
    expect(delivered.reason).not.toBeNull();
    expect(delivered.pulls.map((pull) => pull.kind)).toEqual(["proof", "unknown", "unknown"]);
  });

  test("each UTC day counts its own merges, and a day with an unknown merge shows no count", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T20:00:00Z");
    facts(db, 2, [modified("kernel/mm/Proof.lean", 0, 0)]);
    merge(db, 3, "2026-12-26T09:00:00Z");
    facts(db, 3, [modified("docs/README.md", null, null)]);
    merge(db, 4, "2026-12-26T10:00:00Z");
    const { delivered } = read(db);
    expect(delivered.days).toEqual([
      { day: "2026-12-25T00:00:00.000Z", merges: 2, proofs: 1, proofChanges: 1 },
      { day: "2026-12-26T00:00:00.000Z", merges: 2, proofs: null, proofChanges: null },
    ]);
  });

  test("a merge of another repository, or outside the window, is not counted", () => {
    const db = withFacts();
    merge(db, 1, from);
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", "acme/linux-exp-two");
    merge(db, 3, from - 1);
    merge(db, 4, to);
    const { delivered } = read(db);
    expect(delivered.pulls.map((pull) => pull.number)).toEqual([1]);
    expect(delivered.merges).toBe(1);
  });
});

describe("merge facts as the pipeline's view keeps them, the newest whole row of each merge commit", () => {
  const proof = "kernel/sched/Proof.lean";
  const kinds = (db: Database) => read(db).delivered.pulls.map((pull) => pull.kind);

  test("a newer row of a merge commit with no pull request withdraws its attribution", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified(proof, 1, 0)], { sha: "abc" });
    facts(db, null, [modified(proof, 1, 0)], { sha: "abc" });
    expect(kinds(db)).toEqual(["unknown"]);
  });

  test("its control: a newer row that keeps the pull request gives the kind of the newer files", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified(proof, 0, 0)], { sha: "abc" });
    facts(db, 1, [modified(proof, 1, 0)], { sha: "abc" });
    expect(kinds(db)).toEqual(["proof"]);
  });

  test("two merge commits attributed to one pull request are a conflict, and the merge is unknown", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified(proof, 1, 0)], { sha: "abc" });
    facts(db, 1, [modified(proof, 1, 0)], { sha: "def" });
    expect(kinds(db)).toEqual(["unknown"]);
  });

  test("its control: one merge commit attributed to the pull request gives its kind", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified(proof, 1, 0)], { sha: "abc" });
    facts(db, 2, [modified(proof, 0, 0)], { sha: "def" });
    expect(kinds(db)).toEqual(["proof"]);
  });

  test("facts with no merge time leave the merge unknown", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified(proof, 1, 0)], { mergedAt: null });
    expect(kinds(db)).toEqual(["unknown"]);
  });

  test("its control: the same facts with a merge time give the kind", () => {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified(proof, 1, 0)], { mergedAt: at("2026-12-25T10:00:00Z") });
    expect(kinds(db)).toEqual(["proof"]);
  });

  const gaps: Record<string, (db: Database, number: number) => void> = {
    "no facts": () => undefined,
    "two merge commits": (db, number) => {
      facts(db, number, [modified(proof, 1, 0)], { sha: `a-${number}` });
      facts(db, number, [modified(proof, 1, 0)], { sha: `b-${number}` });
    },
    "no merge time": (db, number) => facts(db, number, [modified(proof, 1, 0)], { mergedAt: null }),
    "changed files not in full": (db, number) => facts(db, number, [modified(proof, 1, null)]),
  };

  test("the reason counts the merges of each kind of incomplete evidence", () => {
    const db = withFacts();
    let number = 0;
    for (const [index, gap] of Object.values(gaps).entries())
      for (let n = 0; n <= index; n += 1) {
        number += 1;
        merge(db, number, at("2026-12-25T00:00:00Z") + number * 60_000);
        gap(db, number);
      }
    const { delivered } = read(db);
    expect(delivered.unknown).toBe(10);
    for (const count of [1, 2, 3, 4]) expect(delivered.reason).toMatch(word(count));
  });

  test("its control: each kind of incomplete evidence alone gives its own reason", () => {
    const reasons = Object.values(gaps).map((gap) => {
      const db = withFacts();
      merge(db, 1, "2026-12-25T10:00:00Z");
      gap(db, 1);
      return read(db).delivered.reason;
    });
    expect(reasons).not.toContain(null);
    expect(new Set(reasons).size).toBe(reasons.length);
  });
});

describe("credited pull requests whose merge the Pulls surface does not know yet", () => {
  function withOneProof() {
    const db = withFacts();
    merge(db, 1, "2026-12-25T10:00:00Z");
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    return db;
  }

  test("are counted as pending beside counts that are kept, not loaded or behind alike", () => {
    const db = withOneProof();
    pull(db, 7, null, { loaded: 0 });
    pull(db, 8, null, { behind: true });
    const { delivered } = read(db);
    expect({
      merges: delivered.merges,
      proofs: delivered.proofs,
      pending: delivered.pending,
    }).toEqual({ merges: 1, proofs: 1, pending: 2 });
  });

  test("its control: loaded pull requests that are not behind, and another repository's, are not", () => {
    const db = withOneProof();
    pull(db, 7, null);
    pull(db, 8, null, { pullRepo: "acme/linux-exp-two", loaded: 0 });
    expect(read(db).delivered.pending).toBe(0);
  });

  test("are unknown while the merges are", () => {
    const db = withOneProof();
    pull(db, 7, null, { loaded: 0 });
    db.run("DELETE FROM surface_preparations WHERE surface = 'pulls'");
    expect(read(db).delivered.pending).toBeNull();
  });
});

describe("merges the pull requests do not cover over the whole window", () => {
  const states: {
    state: string;
    uncovered: (db: Database) => readonly string[];
    covered: (db: Database) => readonly string[];
    carries?: string;
    omits?: string;
  }[] = [
    {
      state: "the experiment names no repository of its own",
      uncovered: () => ["pine-two"],
      covered: () => experiments,
      carries: "pine-two",
    },
    {
      state: "one experiment of the scope names no repository of its own",
      uncovered: () => ["linux-exp-one", "pine-two"],
      covered: () => ["linux-exp-one", "linux-exp-two"],
      carries: "pine-two",
      omits: "linux-exp-one",
    },
    {
      state: "the pull requests have no preparation",
      uncovered: (db) => {
        db.run("DELETE FROM surface_preparations WHERE surface = 'pulls'");
        return experiments;
      },
      covered: () => experiments,
    },
    {
      state: "the pull requests never kept a write",
      uncovered: (db) => {
        prepared(db, "pulls", null, null, { reason: "its refresh took longer than 60 s" });
        return experiments;
      },
      covered: (db) => {
        prepared(db, "pulls", "g1", to, { reason: "its refresh took longer than 60 s" });
        return experiments;
      },
      carries: "its refresh took longer than 60 s",
    },
    {
      state: "the pull requests were read at the window's start",
      uncovered: (db) => {
        prepared(db, "pulls", "g1", from);
        return experiments;
      },
      covered: (db) => {
        prepared(db, "pulls", "g1", from + 1);
        return experiments;
      },
      carries: new Date(from).toISOString(),
    },
  ];

  function withOneProof() {
    const db = withFacts();
    merge(db, 1, from);
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    return db;
  }

  for (const { state, uncovered, covered, carries, omits } of states) {
    test(`${state}: every count is unknown, with a reason`, () => {
      const db = withOneProof();
      const { delivered } = read(db, uncovered(db));
      expect({
        merges: delivered.merges,
        proofs: delivered.proofs,
        proofChanges: delivered.proofChanges,
        unknown: delivered.unknown,
        pending: delivered.pending,
        days: delivered.days,
        pulls: delivered.pulls,
      }).toEqual({
        merges: null,
        proofs: null,
        proofChanges: null,
        unknown: null,
        pending: null,
        days: [],
        pulls: [],
      });
      expect(delivered.reason).not.toBeNull();
      if (carries !== undefined) expect(delivered.reason).toContain(carries);
      if (omits !== undefined) expect(delivered.reason).not.toContain(omits);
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
    const db = withFacts();
    merge(db, 1, "2026-12-25T09:30:00Z");
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T10:00:00Z");
    facts(db, 2, [added("kernel/mm/Proof.lean", 0)]);
    merge(db, 3, "2026-12-25T10:59:59Z");
    facts(db, 3, [modified("kernel/fs/Proof.lean", 0, 0)]);
    merge(db, 4, "2026-12-25T11:00:00Z");
    facts(db, 4, [modified("kernel/net/Proof.lean", 2, 1)]);
    merge(db, 5, "2026-12-25T12:00:00Z");
    return db;
  }
  const span = (db: Database, start: string | number, end: string | number) =>
    proofsMergedIn(
      db,
      read(db),
      typeof start === "string" ? at(start) : start,
      typeof end === "string" ? at(end) : end
    );

  test("count the proofs merged from the span's start up to, not at, its end", () => {
    expect(span(withMerges(), "2026-12-25T10:00:00Z", "2026-12-25T11:00:00Z")).toEqual({
      proofs: 1,
      reason: null,
    });
  });

  test("are unknown, with a reason, when a merge in the span has kind unknown, and known outside it", () => {
    const db = withMerges();
    expect(read(db).delivered.proofs).toBeNull();
    const inside = span(db, "2026-12-25T11:00:00Z", "2026-12-25T13:00:00Z");
    expect(inside.proofs).toBeNull();
    expect(inside.reason).not.toBeNull();
    expect(span(db, "2026-12-25T09:00:00Z", "2026-12-25T12:00:00Z").proofs).toBe(3);
  });

  test("are unknown, with a reason, when the window's merges are", () => {
    const db = withMerges();
    db.run("DELETE FROM surface_preparations WHERE surface = 'pulls'");
    expect(read(db).coveredThrough).toBeNull();
    const unknown = span(db, from, to);
    expect(unknown.proofs).toBeNull();
    expect(unknown.reason).not.toBeNull();
  });

  test("are unknown for a span that ends after the merges are complete, and known up to then", () => {
    const db = withMerges();
    const observed = at("2026-12-25T11:30:00Z");
    prepared(db, "pulls", "g1", observed);
    expect(read(db).coveredThrough).toBe(observed);
    expect(span(db, from, observed + 1).proofs).toBeNull();
    expect(span(db, from, observed).proofs).toBe(3);
  });

  test("are unknown, with a reason, when a pull request that may have merged in the span is pending", () => {
    const db = withMerges();
    pull(db, 9, null, { loaded: 0, closedAt: at("2026-12-25T10:30:00Z") });
    const pending = span(db, "2026-12-25T09:00:00Z", "2026-12-25T11:00:00Z");
    expect(pending.proofs).toBeNull();
    expect(pending.reason).not.toBeNull();
  });

  test("its control: one whose census closed it outside the span leaves the span's proofs known", () => {
    const db = withMerges();
    pull(db, 9, null, { loaded: 0, closedAt: at("2026-12-25T11:30:00Z") });
    expect(span(db, "2026-12-25T09:00:00Z", "2026-12-25T11:00:00Z")).toEqual({
      proofs: 2,
      reason: null,
    });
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
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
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
    facts(db, 1, [modified("kernel/sched/Proof.lean", 1, 0)]);
    const { source, delivered } = read(db);
    expect(source).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
    expect(delivered.unknown).toBe(1);
  });
});
