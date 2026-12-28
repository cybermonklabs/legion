import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import type { MergeKind } from "./contract";
import { migrations } from "./index";
import { type ExperimentConfiguration, mergeFactsSurface, readMerges } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const generation = "g2";
const repo = "acme/linux-exp-one";
const experiments = ["linux-exp-one"];
const configured: ExperimentConfiguration = { owner: "acme", project: "LINUX" };
const word = (value: number) => new RegExp(`\\b${value}\\b`);
const proof = "kernel/sched/Proof.lean";

const prepared = (
  db: Database,
  prepareGeneration: string | null,
  observedAt: number | null,
  { reason = null, failedAt = null }: { reason?: string | null; failedAt?: number | null } = {}
) =>
  db.run("INSERT OR REPLACE INTO surface_preparations VALUES (?, ?, ?, NULL, ?, ?)", [
    mergeFactsSurface,
    prepareGeneration,
    observedAt,
    failedAt,
    reason,
  ]);

interface Coverage {
  coverageRepo?: string;
  since?: number;
  until?: number;
  consistent?: 0 | 1;
  state?: string | null;
  coveredFrom?: number | null;
  coveredUntil?: number | null;
  reason?: string | null;
}

function covered(
  db: Database,
  {
    coverageRepo = repo,
    since = from - 86_400_000,
    until = to + 3_600_000,
    consistent = 1,
    state = "complete",
    coveredFrom = from - 86_400_000,
    coveredUntil = to + 3_600_000,
    reason = null,
  }: Coverage = {}
) {
  db.run(
    `INSERT OR REPLACE INTO experiment_merge_coverage
       (repo, requested_since, requested_until, consistent, repository_id, version, covered_from,
        covered_until, run_at, state, reason)
     VALUES (?, ?, ?, ?, 4001, 'v1', ?, ?, ?, ?, ?)`,
    [coverageRepo, since, until, consistent, coveredFrom, coveredUntil, to, state, reason]
  );
}

function model({ read = true, cover = true }: { read?: boolean; cover?: boolean } = {}) {
  const { db } = openModel(":memory:", migrations);
  if (read) prepared(db, generation, to);
  if (cover) covered(db);
  return db;
}

interface File {
  oldPath: string | null;
  newPath: string | null;
  status: string;
  before: number | null;
  after: number | null;
  complete?: 0 | 1;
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
  status: "deleted",
  before,
  after: null,
});
const moved =
  (status: string) =>
  (
    oldPath: string | null,
    newPath: string | null,
    before: number | null,
    after: number | null
  ) => ({
    oldPath,
    newPath,
    status,
    before,
    after,
  });
const renamed = moved("renamed");
const copied = moved("copied");

const hasProofSide = (files: readonly File[]) =>
  files.some((file) =>
    [file.oldPath, file.newPath].some(
      (path) => path?.split("/").at(-1) === "Proof.lean" && !path.startsWith("LinuxProof/")
    )
  );

function files(db: Database, sha: string, kind: string, list: readonly File[], factRepo = repo) {
  for (const file of list)
    db.run(
      `INSERT INTO experiment_merge_files
         (repo, sha, kind, old_path, new_path, status, sorry_before, sorry_after, complete)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      [
        factRepo,
        sha,
        kind,
        file.oldPath,
        file.newPath,
        file.status,
        file.before,
        file.after,
        file.complete ?? 1,
      ]
    );
}

function merge(
  db: Database,
  number: number | null,
  mergedAt: string | number | null,
  list: readonly File[],
  {
    sha = `sha-${number}`,
    factRepo = repo,
    attribution = "matched",
    evidence = hasProofSide(list) ? "complete" : "no_proof_path",
  }: { sha?: string; factRepo?: string; attribution?: string; evidence?: string } = {}
) {
  db.run(
    `INSERT INTO experiment_merge_facts
       (repo, sha, kind, repository_id, number, merged_at, attribution, evidence)
     VALUES (?, ?, 'merge', 4001, ?, ?, ?, ?)`,
    [
      factRepo,
      sha,
      number,
      typeof mergedAt === "string" ? at(mergedAt) : mergedAt,
      attribution,
      evidence,
    ]
  );
  files(db, sha, "merge", list, factRepo);
}

function commit(
  db: Database,
  sha: string,
  prState: string,
  committedAt: string,
  list: readonly File[],
  evidence = hasProofSide(list) ? "complete" : "no_proof_path"
) {
  db.run(
    `INSERT INTO experiment_merge_facts
       (repo, sha, kind, repository_id, pr_state, committed_at, evidence)
     VALUES (?, ?, 'commit', 4001, ?, ?, ?)`,
    [repo, sha, prState, at(committedAt), evidence]
  );
  files(db, sha, "commit", list);
}

const read = (
  db: Database,
  names: readonly string[] = experiments,
  configuration: ExperimentConfiguration = configured
) => readMerges(db, names, from, to, generation, configuration);

const counts = (
  db: Database,
  names?: readonly string[],
  configuration?: ExperimentConfiguration
) => {
  const { delivered } = read(db, names, configuration);
  return {
    merges: delivered.merges,
    proofs: delivered.proofs,
    proofChanges: delivered.proofChanges,
    unknown: delivered.unknown,
  };
};
const unknownCounts = { merges: null, proofs: null, proofChanges: null, unknown: null };

describe("the kind of each merge, by the published rule", () => {
  const rule: { from: string; files: File[]; kind: MergeKind; evidence?: string }[] = [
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
      from: "v-experiment-merge-facts, exact basename Proof.lean, except LinuxProof/**",
      files: [modified("LinuxProof/T/Proof.lean", 1, 0)],
      kind: "other",
    },
    {
      from: "v-experiment-merge-facts, pair old and new paths before filtering: a rename away from a proof path touches a proof file",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/a/F/Old.lean", 0, 0)],
      kind: "proofChange",
    },
    {
      from: "v-experiment-merge-facts, pair old and new paths before filtering: a rename away needs no count on its new path",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/a/F/Old.lean", 1, null)],
      kind: "proofChange",
    },
    {
      from: "v-experiment-merge-facts, pair old and new paths before filtering: a file renamed to Proof.lean is a new proof file with zero placeholders",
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
      from: "v-experiment-merge-facts, missing input is not zero: a deleted proof file with no count",
      files: [removed("Linux/a/F/Proof.lean", null)],
      kind: "unknown",
    },
    {
      from: "v-experiment-merge-facts, a complete diff with no proof path is distinct from missing evidence",
      files: [],
      kind: "other",
      evidence: "no_proof_path",
    },
    {
      from: "v-experiment-merge-facts, missing input is not zero: an incomplete row with no entries",
      files: [],
      kind: "unknown",
      evidence: "incomplete",
    },
    {
      from: "v-experiment-merge-facts, missing input is not zero: an entry that is not complete",
      files: [{ ...modified("Linux/a/F/Proof.lean", 1, 0), complete: 0 }],
      kind: "unknown",
    },
    {
      from: "spec §3, a merge whose evidence is not complete is unknown: complete evidence that lists no proof file does not agree with itself",
      files: [],
      kind: "unknown",
      evidence: "complete",
    },
    {
      from: "spec §3, a merge whose evidence is not complete is unknown: a list said to change no proof file that holds one",
      files: [modified("Linux/a/F/Proof.lean", 1, 0)],
      kind: "unknown",
      evidence: "no_proof_path",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: added with an old path",
      files: [moved("added")("Linux/a/F/Old.lean", "Linux/a/F/Proof.lean", null, 0)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: added with a before count",
      files: [moved("added")(null, "Linux/a/F/Proof.lean", 1, 0)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: renamed with no old path",
      files: [renamed(null, "Linux/a/F/Proof.lean", null, 0)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: copied with no old path",
      files: [copied(null, "Linux/a/G/Proof.lean", null, 0)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: removed with a new path",
      files: [moved("deleted")("Linux/a/F/Proof.lean", "Linux/a/F/Proof.lean", 1, null)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: removed with an after count",
      files: [moved("deleted")("Linux/a/F/Proof.lean", null, 1, 0)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a renamed proof file with both paths but no count on a proof side",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, null)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: modified with both paths null",
      files: [modified("Linux/a/F/Proof.lean", 1, 0), moved("modified")(null, null, null, null)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status and path combination the rule does not define: unchanged with moving counts",
      files: [moved("unchanged")("Linux/a/F/Proof.lean", "Linux/a/F/Proof.lean", 1, 0)],
      kind: "unknown",
    },
    {
      from: "fix item 1, a status the rule does not name",
      files: [moved("typechange")("Linux/a/F/Proof.lean", "Linux/a/F/Proof.lean", 1, 0)],
      kind: "unknown",
    },
    {
      from: "a proof file is new only when a merge adds, copies or renames it: modified with no old path",
      files: [moved("modified")(null, "Linux/a/F/Proof.lean", null, 0)],
      kind: "unknown",
    },
    {
      from: "a proof file is new only when a merge adds, copies or renames it: modified with no old path and a before count",
      files: [moved("modified")(null, "Linux/a/F/Proof.lean", 1, 0)],
      kind: "unknown",
    },
    {
      from: "a proof file is new only when a merge adds, copies or renames it: unchanged with no old path",
      files: [moved("unchanged")(null, "Linux/a/F/Proof.lean", null, 0)],
      kind: "unknown",
    },
    {
      from: "a proof file is new only when a merge adds, copies or renames it: changed with no old path",
      files: [moved("changed")(null, "Linux/a/F/Proof.lean", null, 0)],
      kind: "unknown",
    },
    {
      from: "a modified file keeps its path: modified with no new path",
      files: [moved("modified")("Linux/a/F/Proof.lean", null, 1, null)],
      kind: "unknown",
    },
    {
      from: "a modified file keeps its path: modified with two different paths",
      files: [moved("modified")("Linux/A/Proof.lean", "Linux/B/Proof.lean", 1, 0)],
      kind: "unknown",
    },
  ];
  for (const { from: clause, files: list, kind, evidence } of rule)
    test(`${clause}: kind ${kind}`, () => {
      const db = model();
      merge(db, 1, "2026-12-25T10:00:00Z", list, evidence === undefined ? {} : { evidence });
      expect(read(db).delivered.pulls.map((pull) => pull.kind)).toEqual([kind]);
    });

  test("a delivered proof counts once, however many proof files it lowers", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [
      modified("kernel/sched/Proof.lean", 1, 0),
      modified("kernel/mm/Proof.lean", 2, 0),
      modified("kernel/fs/Proof.lean", 0, 1),
    ]);
    expect({ ...counts(db), reason: read(db).delivered.reason }).toEqual({
      merges: 1,
      proofs: 1,
      proofChanges: 0,
      unknown: 0,
      reason: null,
    });
  });

  test("a merge lists the paths it changed, the old path of a removed file, with its sha and number", () => {
    const db = model();
    merge(
      db,
      7,
      "2026-12-25T10:00:00Z",
      [
        renamed("kernel/old/Proof.lean", "kernel/sched/Proof.lean", 1, 0),
        removed("kernel/gone/Proof.lean", 0),
      ],
      { sha: "c0ffee" }
    );
    expect(read(db).delivered.pulls).toEqual([
      {
        repo,
        number: 7,
        sha: "c0ffee",
        mergedAt: "2026-12-25T10:00:00.000Z",
        kind: "proof",
        changedPaths: ["kernel/gone/Proof.lean", "kernel/sched/Proof.lean"],
      },
    ]);
  });

  test("merges whose evidence is not complete leave the counts unknown, and the merge count known", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", [], { evidence: "incomplete" });
    merge(db, 3, "2026-12-25T12:00:00Z", [modified("kernel/mm/Proof.lean", 1, null)]);
    expect(counts(db)).toEqual({ merges: 3, proofs: null, proofChanges: null, unknown: 2 });
    expect(read(db).delivered.pulls.map((pull) => pull.kind)).toEqual([
      "proof",
      "unknown",
      "unknown",
    ]);
  });

  test("each UTC day counts its own merges, and a day with an unknown merge shows no proof count", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T20:00:00Z", [modified("kernel/mm/Proof.lean", 0, 0)]);
    merge(db, 3, "2026-12-26T09:00:00Z", []);
    merge(db, 4, "2026-12-26T10:00:00Z", [], { evidence: "incomplete" });
    expect(read(db).delivered.days).toEqual([
      { day: "2026-12-25T00:00:00.000Z", merges: 2, proofs: 1, proofChanges: 1 },
      { day: "2026-12-26T00:00:00.000Z", merges: 2, proofs: null, proofChanges: null },
    ]);
  });

  test("a merge of another repository, or outside the window, is not counted", () => {
    const db = model();
    covered(db, { coverageRepo: "acme/linux-exp-two" });
    merge(db, 1, from, [modified(proof, 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", [modified(proof, 1, 0)], {
      factRepo: "acme/linux-exp-two",
    });
    merge(db, 3, from - 1, [modified(proof, 1, 0)]);
    merge(db, 4, to, [modified(proof, 1, 0)]);
    const { delivered } = read(db);
    expect([delivered.merges, delivered.pulls.map((pull) => pull.number)]).toEqual([1, [1]]);
  });
});

describe("merges whose attribution the facts do not settle", () => {
  const attributions: [string, string, number | null, number | null][] = [
    ["no positive pull request number", "unattributed", null, at("2026-12-25T10:00:00Z")],
    ["one pull request for two merge commits", "shas", 7, at("2026-12-25T10:00:00Z")],
  ];
  for (const [state, attribution, number, mergedAt] of attributions)
    test(`${state}: the merge has kind unknown and the counts it is in are unknown`, () => {
      const db = model();
      merge(db, number, mergedAt, [modified(proof, 1, 0)], { sha: "abc", attribution });
      expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 1 });
      expect(read(db).delivered.pulls.map((pull) => [pull.number, pull.kind])).toEqual([
        [number, "unknown"],
      ]);
    });

  test("its control: a matched merge with the same files is a delivered proof", () => {
    const db = model();
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "abc" });
    expect(counts(db)).toEqual({ merges: 1, proofs: 1, proofChanges: 0, unknown: 0 });
  });

  for (const [state, attribution] of [
    ["no merge time", "unattributed"],
    ["two merge times", "times"],
  ] as const)
    test(`a merge with ${state} could fall in any period, so every count of every window is unknown`, () => {
      const db = model();
      merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
      merge(db, 2, null, [modified(proof, 1, 0)], { attribution });
      expect(counts(db)).toEqual(unknownCounts);
      expect(read(db).delivered.reason).not.toBeNull();
    });
});

describe("the reason a merge's kind is unknown names its gap", () => {
  const gaps: Record<string, { cause: RegExp; add: (db: Database, n: number) => void }> = {
    attribution: {
      cause: /pull request/,
      add: (db, n) =>
        merge(db, null, from + n * 60_000, [modified(proof, 1, 0)], {
          sha: `a${n}`,
          attribution: "unattributed",
        }),
    },
    count: {
      cause: /count/,
      add: (db, n) => merge(db, n, from + n * 60_000, [modified(proof, 1, null)]),
    },
    files: {
      cause: /complete/,
      add: (db, n) => merge(db, n, from + n * 60_000, [], { evidence: "incomplete" }),
    },
    fit: {
      cause: /status/,
      add: (db, n) =>
        merge(db, n, from + n * 60_000, [moved("added")("Old.lean", "x/Proof.lean", null, 0)]),
    },
  };

  test("each gap alone gives a reason that names its own cause and no other's", () => {
    for (const [name, { cause, add }] of Object.entries(gaps)) {
      const db = model();
      add(db, 1);
      const { reason } = read(db).delivered;
      expect([name, cause.test(reason ?? "")]).toEqual([name, true]);
      for (const [other, { cause: otherCause }] of Object.entries(gaps))
        if (other !== name)
          expect([name, other, otherCause.test(reason ?? "")]).toEqual([name, other, false]);
    }
  });

  test("the reason counts the merges of each gap", () => {
    const db = model();
    let n = 0;
    for (const [index, { add }] of Object.values(gaps).entries())
      for (let copy = 0; copy <= index; copy += 1) add(db, ++n);
    const { delivered } = read(db);
    expect(delivered.unknown).toBe(10);
    for (const count of [1, 2, 3, 4]) expect(delivered.reason).toMatch(word(count));
  });
});

describe("the merges of a window are known only where the read's coverage holds the window", () => {
  test("an installed facts table with no rows and no coverage is unknown, never 0", () => {
    const db = model({ cover: false });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).not.toBeNull();
  });

  test("a covered window with no merge has 0 merges and 0 proofs", () => {
    expect(counts(model())).toEqual({ merges: 0, proofs: 0, proofChanges: 0, unknown: 0 });
  });

  test("coverage that ends before the window's end is unknown", () => {
    const db = model({ cover: false });
    covered(db, { coveredUntil: to - 1 });
    expect(counts(db)).toEqual(unknownCounts);
  });

  test("coverage that starts after the window's start is unknown", () => {
    const db = model({ cover: false });
    covered(db, { coveredFrom: from + 1 });
    expect(counts(db)).toEqual(unknownCounts);
  });

  test("its control: coverage from exactly the window's start through exactly its end is known", () => {
    const db = model({ cover: false });
    covered(db, { coveredFrom: from, coveredUntil: to, since: from, until: to });
    expect(counts(db)).toEqual({ merges: 0, proofs: 0, proofChanges: 0, unknown: 0 });
  });

  test("two repositories, one covered, are unknown", () => {
    const db = model();
    expect(counts(db, ["linux-exp-one", "linux-exp-two"])).toEqual(unknownCounts);
    covered(db, { coverageRepo: "acme/linux-exp-two" });
    expect(counts(db, ["linux-exp-one", "linux-exp-two"]).merges).toBe(0);
  });

  test("a state other than complete is unknown, with the coverage row's own reason", () => {
    const db = model({ cover: false });
    covered(db, { state: "partial", reason: "the walk stopped at a rewritten base" });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain("the walk stopped at a rewritten base");
  });

  test("an answer with no coverage row is unknown", () => {
    const db = model({ cover: false });
    covered(db, { state: null, coveredFrom: null, coveredUntil: null });
    expect(counts(db)).toEqual(unknownCounts);
  });

  test("without a reason of the read's own, the reason is the brief's not-verified text", () => {
    const reasons = [
      model({ cover: false }),
      (() => {
        const db = model({ cover: false });
        covered(db, { coveredUntil: to - 1 });
        return db;
      })(),
    ].map((db) => read(db).delivered.reason);
    expect(reasons).toEqual([
      "Merge coverage for this repository and period is not verified.",
      "Merge coverage for this repository and period is not verified.",
    ]);
  });

  test("an answer whose rows name two publications is unknown, with a reason of its own", () => {
    const db = model({ cover: false });
    covered(db, { consistent: 0, state: null, coveredFrom: null, coveredUntil: null });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain(repo);
  });

  test("a window outside the period the read asked for is unknown, with a reason of its own", () => {
    const db = model({ cover: false });
    covered(db, { since: from + 3_600_000 });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain(repo);
  });

  test("a known merge with incomplete proof-file evidence is a merge of unknown kind, never an absent merge", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [], { evidence: "incomplete" });
    expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 1 });
  });
});

describe("the experiments' repositories come from the configured owner", () => {
  test("a facts row of another owner's repository with the same name is not counted", () => {
    const db = model();
    covered(db, { coverageRepo: "other/linux-exp-one" });
    merge(db, 9, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], {
      factRepo: "other/linux-exp-one",
    });
    const { delivered } = read(db);
    expect([delivered.repositories, delivered.merges]).toEqual([[repo], 0]);
  });

  test("with no owner configured, the merges are unknown and the reason names ACTIVITY_EXPERIMENT_REPOSITORY_OWNER", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    expect(counts(db, experiments, { ...configured, owner: undefined })).toEqual(unknownCounts);
    expect(read(db, experiments, { ...configured, owner: undefined }).delivered.reason).toContain(
      "ACTIVITY_EXPERIMENT_REPOSITORY_OWNER"
    );
  });

  test("with no project configured, the merges are unknown and the reason names ACTIVITY_EXPERIMENT_PROJECT", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    expect(counts(db, experiments, { ...configured, project: undefined })).toEqual(unknownCounts);
    expect(read(db, experiments, { ...configured, project: undefined }).delivered.reason).toContain(
      "ACTIVITY_EXPERIMENT_PROJECT"
    );
  });

  test("an experiment that names no repository makes the merges unknown, and the reason names it", () => {
    const db = model();
    expect(counts(db, ["linux-exp-one", "pine-two"])).toEqual(unknownCounts);
    expect(read(db, ["linux-exp-one", "pine-two"]).delivered.reason).toContain("pine-two");
  });
});

describe("commits pushed outside a pull request", () => {
  test("a direct push that adds a proof file is listed as a change outside a pull request, and is not counted", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    commit(db, "d1", "direct", "2026-12-25T12:00:00Z", [added("kernel/mm/Proof.lean", 0)]);
    const { delivered } = read(db);
    expect(counts(db)).toEqual({ merges: 1, proofs: 1, proofChanges: 0, unknown: 0 });
    expect(delivered.days).toEqual([
      { day: "2026-12-25T00:00:00.000Z", merges: 1, proofs: 1, proofChanges: 0 },
    ]);
    expect(delivered.commits).toEqual([
      {
        repo,
        sha: "d1",
        committedAt: "2026-12-25T12:00:00.000Z",
        kind: "proof",
        changedPaths: ["kernel/mm/Proof.lean"],
      },
    ]);
  });

  test("a direct push that touches no proof file is not listed", () => {
    const db = model();
    commit(db, "d2", "direct", "2026-12-25T12:00:00Z", []);
    expect(read(db).delivered.commits).toEqual([]);
  });

  test("an unresolved commit touching a proof file leaves the delivered proofs unknown, with a reason", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    commit(db, "u1", "conflict", "2026-12-25T12:00:00Z", [modified("kernel/mm/Proof.lean", 1, 0)]);
    const { delivered } = read(db);
    expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 0 });
    expect(delivered.reason).toMatch(/pull request/);
    expect(delivered.commits).toEqual([]);
  });

  test("an unresolved commit touching no proof file has no effect on proofs", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    commit(db, "u2", "none", "2026-12-25T12:00:00Z", []);
    expect({ ...counts(db), reason: read(db).delivered.reason }).toEqual({
      merges: 1,
      proofs: 1,
      proofChanges: 0,
      unknown: 0,
      reason: null,
    });
  });

  test("a none commit touching a proof file is unknown, and not listed as a direct push", () => {
    const db = model();
    commit(db, "n1", "none", "2026-12-25T12:00:00Z", [added("kernel/mm/Proof.lean", 0)]);
    const { delivered } = read(db);
    expect([delivered.merges, delivered.proofs, delivered.commits]).toEqual([0, null, []]);
  });

  test("an unresolved commit whose evidence is not complete may touch a proof file, so the proofs are unknown", () => {
    const db = model();
    commit(db, "n2", "none", "2026-12-25T12:00:00Z", [], "incomplete");
    expect(read(db).delivered.proofs).toBeNull();
  });

  test("an unresolved commit outside the window has no effect on its proofs", () => {
    const db = model();
    commit(db, "n3", "none", "2026-12-27T00:00:00Z", [added("kernel/mm/Proof.lean", 0)]);
    expect(read(db).delivered.proofs).toBe(0);
  });
});

describe("the age of the merges the page shows", () => {
  test("a facts read of this data set is current", () => {
    expect(read(model()).source).toEqual({ observedAt: new Date(to).toISOString(), reason: null });
  });

  test("a facts read kept from an earlier refresh shows its own time and the later failure", () => {
    const db = model({ read: false });
    const observed = at("2026-12-26T18:00:00Z");
    prepared(db, "g1", observed, {
      reason: "its refresh failed: the store refused the read (ClickHouse 60)",
      failedAt: at("2026-12-26T19:00:00Z"),
    });
    expect(read(db).source).toEqual({
      observedAt: new Date(observed).toISOString(),
      reason: "its refresh failed: the store refused the read (ClickHouse 60)",
    });
  });

  test("a facts step that never kept a write leaves the section unknown with the store's reason and its time, never zero", () => {
    const db = model({ read: false, cover: false });
    prepared(db, null, null, {
      reason: "its refresh failed: the store refused the read (ClickHouse 60)",
      failedAt: at("2026-12-26T19:00:00Z"),
    });
    const { source, delivered } = read(db);
    expect(counts(db)).toEqual(unknownCounts);
    expect(source.observedAt).toBeNull();
    expect(source.reason).toContain("ClickHouse 60");
    expect(delivered.reason).toContain("ClickHouse 60");
    expect(delivered.reason).toContain("26 Dec, 19:00 UTC");
  });

  test("a facts step that never ran leaves the section unknown, with a reason", () => {
    const db = model({ read: false });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).not.toBeNull();
  });
});
