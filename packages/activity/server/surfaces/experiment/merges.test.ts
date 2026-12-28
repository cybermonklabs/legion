import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import type { MergeKind } from "./contract";
import { migrations } from "./index";
import { experimentIdOf, mergeFactsSurface, readMerges } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const hour = 3_600_000;
const generation = "g2";
const repo = "acme/linux-exp-one";
const experimentId = "linux-exp-one";
const experiments = [experimentId];
const runKey = "one-launch-1";
const launched = '["experiment_path"]';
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

const segmentOf = (name: string, repositoryId: number, registration = "1") =>
  JSON.stringify([repositoryId, name, registration]);

interface Coverage {
  experiment?: string;
  coverageRepo?: string;
  repositoryId?: number;
  since?: number;
  until?: number;
  consistent?: 0 | 1;
  row?: boolean;
  state?: string | null;
  coveredFrom?: number | null;
  coveredUntil?: number | null;
  reason?: string | null;
  key?: string;
  version?: string;
}

function covered(
  db: Database,
  {
    experiment = experimentId,
    coverageRepo = repo,
    repositoryId = 4001,
    since = from - 24 * hour,
    until = to + hour,
    consistent = 1,
    row = true,
    state = "complete",
    coveredFrom = from - 24 * hour,
    coveredUntil = to + hour,
    reason = null,
    key = runKey,
    version = "v1",
  }: Coverage = {}
) {
  db.run(
    `INSERT OR REPLACE INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
     VALUES (?, ?, ?, ?, ?, ?, ?)`,
    [
      experiment,
      since,
      until,
      consistent,
      consistent ? key : null,
      consistent ? version : null,
      consistent ? to : null,
    ]
  );
  if (consistent && row)
    db.run(
      `INSERT OR REPLACE INTO experiment_merge_coverage
         (experiment_id, requested_since, segment, repository_id, repo, registration_version,
          measure, covered_from, covered_until, extended_at, state, reason)
       VALUES (?, ?, ?, ?, ?, '1', 'proofs', ?, ?, NULL, ?, ?)`,
      [
        experiment,
        since,
        segmentOf(coverageRepo, repositoryId),
        repositoryId,
        coverageRepo,
        coveredFrom,
        coveredUntil,
        state,
        reason,
      ]
    );
}

const member = (db: Database, id: string, evidence = launched, session = id) =>
  db.run("INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, ?)", [
    id,
    session,
    from,
    evidence,
  ]);

function model({ read = true, cover = true }: { read?: boolean; cover?: boolean } = {}) {
  const { db } = openModel(":memory:", migrations);
  member(db, "linux-exp-one");
  member(db, "linux-exp-two");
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

interface Place {
  experiment?: string;
  since?: number;
  factRepo?: string;
  repositoryId?: number;
}

function files(
  db: Database,
  sha: string,
  kind: string,
  list: readonly File[],
  {
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
  }: Place = {}
) {
  for (const file of list)
    db.run(
      `INSERT INTO experiment_merge_files
         (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
          sorry_before, sorry_after, complete)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      [
        experiment,
        since,
        segmentOf(factRepo, repositoryId),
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
    attribution = "matched",
    evidence = hasProofSide(list) ? "complete" : "no_proof_path",
    ...place
  }: { sha?: string; attribution?: string; evidence?: string } & Place = {}
) {
  const {
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
  } = place;
  db.run(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
        merged_at, attribution, evidence)
     VALUES (?, ?, ?, ?, 'merge', ?, ?, ?, ?, ?, ?)`,
    [
      experiment,
      since,
      segmentOf(factRepo, repositoryId),
      sha,
      repositoryId,
      factRepo,
      number,
      typeof mergedAt === "string" ? at(mergedAt) : mergedAt,
      attribution,
      evidence,
    ]
  );
  files(db, sha, "merge", list, place);
}

function commit(
  db: Database,
  sha: string,
  prState: string,
  committedAt: string | null,
  list: readonly File[],
  evidence = hasProofSide(list) ? "complete" : "no_proof_path"
) {
  db.run(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, pr_state,
        committed_at, evidence)
     VALUES (?, ?, ?, ?, 'commit', 4001, ?, ?, ?, ?)`,
    [
      experimentId,
      from - 24 * hour,
      segmentOf(repo, 4001),
      sha,
      repo,
      prState,
      committedAt === null ? null : at(committedAt),
      evidence,
    ]
  );
  files(db, sha, "commit", list);
}

const read = (
  db: Database,
  names: readonly string[] = experiments,
  project: string | null = "LINUX"
) => readMerges(db, names, from, to, generation, project ?? undefined);

const counts = (db: Database, names?: readonly string[], project?: string | null) => {
  const { delivered } = read(db, names, project);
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
        repositoryId: 4001,
        runKey,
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

  test("a merge of another experiment's answer, or outside the window, is not counted", () => {
    const db = model();
    const two = { experiment: "linux-exp-two", repositoryId: 4002 };
    covered(db, { ...two, coverageRepo: "acme/linux-exp-two" });
    merge(db, 1, from, [modified(proof, 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", [modified(proof, 1, 0)], {
      ...two,
      factRepo: "acme/linux-exp-two",
    });
    merge(db, 3, from - 1, [modified(proof, 1, 0)]);
    merge(db, 4, to, [modified(proof, 1, 0)]);
    const { delivered } = read(db);
    expect([delivered.merges, delivered.pulls.map((pull) => pull.number)]).toEqual([1, [1]]);
  });
});

describe("merges whose attribution the facts do not settle", () => {
  test("a merge with no positive pull request number has kind unknown, and the counts it is in are unknown", () => {
    const db = model();
    merge(db, null, at("2026-12-25T10:00:00Z"), [modified(proof, 1, 0)], {
      sha: "abc",
      attribution: "unattributed",
    });
    expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 1 });
    expect(read(db).delivered.pulls.map((pull) => [pull.number, pull.kind])).toEqual([
      [null, "unknown"],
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

  test("two experiments, one read, are unknown", () => {
    const db = model();
    expect(counts(db, ["linux-exp-one", "linux-exp-two"])).toEqual(unknownCounts);
    covered(db, { experiment: "linux-exp-two", coverageRepo: "acme/linux-exp-two" });
    expect(counts(db, ["linux-exp-one", "linux-exp-two"]).merges).toBe(0);
  });

  test("a state other than complete is unknown, with the coverage row's own reason", () => {
    const db = model({ cover: false });
    covered(db, { state: "partial", reason: "the walk stopped at a rewritten base" });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain("the walk stopped at a rewritten base");
  });

  test("an answer with no coverage row names no source for the experiment: the merges are unknown, and no source is disclosed", () => {
    const db = model({ cover: false });
    covered(db, { row: false });
    const { delivered } = read(db);
    expect(counts(db)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("names no source");
    expect(delivered.reason).toContain(experimentId);
    expect(delivered.repositories).toEqual([]);
  });

  test("an experiment never read is unknown, with a reason that names it", () => {
    const db = model({ cover: false });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain(experimentId);
  });

  test("without a reason of the read's own, the reason of a source not covered over the window is the brief's not-verified text", () => {
    const db = model({ cover: false });
    covered(db, { coveredUntil: to - 1 });
    expect(read(db).delivered.reason).toBe(
      "Merge coverage for this repository and period is not verified."
    );
  });

  test("an answer whose rows do not agree is unknown, with the reason that the rows of one answer do not agree, naming the experiment", () => {
    const db = model({ cover: false });
    covered(db, { consistent: 0 });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain("do not agree");
    expect(read(db).delivered.reason).toContain(experimentId);
  });

  test("a window outside the period the read asked for is unknown, with a reason that names the experiment", () => {
    const db = model({ cover: false });
    covered(db, { since: from + hour });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain(experimentId);
  });

  test("a known merge with incomplete proof-file evidence is a merge of unknown kind, never an absent merge", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [], { evidence: "incomplete" });
    expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 1 });
  });
});

describe("the read is asked for each experiment's ID; a source is shown only for audit", () => {
  test("each source the read names is listed with its repository name, GitHub ID and the run key the read resolved", () => {
    const db = model();
    merge(db, 9, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    const { delivered } = read(db);
    expect([
      delivered.repositories,
      delivered.pulls.map((pull) => [pull.repositoryId, pull.runKey]),
    ]).toEqual([[{ repo, repositoryId: 4001, runKey }], [[4001, runKey]]]);
  });

  test("with no project configured, the merges are unknown and the reason names ACTIVITY_EXPERIMENT_PROJECT", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    expect(counts(db, experiments, null)).toEqual(unknownCounts);
    expect(read(db, experiments, null).delivered.reason).toContain("ACTIVITY_EXPERIMENT_PROJECT");
  });

  test("an experiment with no ID the read takes makes the merges unknown, and the reason names it", () => {
    const db = model();
    expect(counts(db, ["linux-exp-one", "pine-two"])).toEqual(unknownCounts);
    expect(read(db, ["linux-exp-one", "pine-two"]).delivered.reason).toContain("pine-two");
  });

  test("an experiment with no ID the read takes, with no project configured, gives a reason that names both", () => {
    const reason = read(model(), ["linux-exp-one", "pine-two"], null).delivered.reason;
    expect([reason?.includes("pine-two"), reason?.includes("ACTIVITY_EXPERIMENT_PROJECT")]).toEqual(
      [true, true]
    );
  });

  test("one launch whose experiment ID and run key differ: its merges count under the experiment, and the run key is shown for audit", () => {
    const db = model({ cover: false });
    member(db, "pine-two");
    const pine = { experiment: "pine-two", repositoryId: 5005 };
    covered(db, { ...pine, coverageRepo: "acme/linux-exp-pine-two", key: "pt-launch-7" });
    merge(db, 3, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], {
      ...pine,
      factRepo: "acme/linux-exp-pine-two",
    });
    const { delivered } = read(db, ["pine-two"]);
    expect([
      delivered.merges,
      delivered.proofs,
      delivered.pulls.map((pull) => [pull.number, pull.runKey]),
      delivered.repositories.map((source) => source.runKey),
    ]).toEqual([1, 1, [[3, "pt-launch-7"]], ["pt-launch-7"]]);
  });
});

describe("one merge revision counts once", () => {
  test("two segments of one run that both name one merge revision (repository ID and sha) count it once", () => {
    const db = model();
    const renamed = { factRepo: "acme/old-name" };
    covered(db, { coverageRepo: "acme/old-name" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1", ...renamed });
    expect(counts(db)).toEqual({ merges: 1, proofs: 1, proofChanges: 0, unknown: 0 });
  });

  test("two experiments of one scope sharing a repository and a pull request count it once", () => {
    const db = model();
    covered(db, { experiment: "linux-exp-two" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], {
      sha: "m1",
      experiment: "linux-exp-two",
    });
    expect(counts(db, ["linux-exp-one", "linux-exp-two"])).toEqual({
      merges: 1,
      proofs: 1,
      proofChanges: 0,
      unknown: 0,
    });
  });

  test("its control: two revisions of one repository are two merges", () => {
    const db = model();
    covered(db, { experiment: "linux-exp-two" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 8, "2026-12-25T11:00:00Z", [modified(proof, 1, 0)], {
      sha: "m2",
      experiment: "linux-exp-two",
    });
    expect(counts(db, ["linux-exp-one", "linux-exp-two"]).merges).toBe(2);
  });
});

describe("a zero needs every segment complete", () => {
  test("two segments, both complete over the window, with no merge: 0", () => {
    const db = model();
    covered(db, { coverageRepo: "acme/helper", repositoryId: 4002 });
    expect(counts(db)).toEqual({ merges: 0, proofs: 0, proofChanges: 0, unknown: 0 });
  });

  test("its control: the same input with one segment partial is unknown", () => {
    const db = model();
    covered(db, { coverageRepo: "acme/helper", repositoryId: 4002, state: "partial" });
    expect(counts(db)).toEqual(unknownCounts);
  });
});

describe("a period of more than seven days is read in pieces", () => {
  const split = from + 24 * hour;
  const pieces = (second: Coverage = {}) => {
    const db = model({ cover: false });
    covered(db, { since: from - 24 * hour, until: split, coveredUntil: split });
    covered(db, { since: split, until: to + hour, coveredFrom: split, ...second });
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    merge(db, 2, "2026-12-26T10:00:00Z", [modified(proof, 1, 0)], { since: split });
    return db;
  };

  test("a window across two pieces gives the merges of both, each counted once", () => {
    const db = pieces();
    expect([counts(db), read(db).delivered.pulls.map((pull) => pull.number)]).toEqual([
      { merges: 2, proofs: 2, proofChanges: 0, unknown: 0 },
      [1, 2],
    ]);
  });

  test("its control: the same input with the second piece's segment partial is unknown", () => {
    expect(counts(pieces({ state: "partial" }))).toEqual(unknownCounts);
  });

  test("pieces that name two publications are unknown, with a reason that says so", () => {
    const db = pieces({ version: "v2" });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain("publication");
  });

  test("pieces that name two run keys are unknown, with a reason that says so", () => {
    const db = pieces({ key: "one-launch-2" });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain("run key");
  });

  test("a merge counts only in the piece that holds its merge time", () => {
    const db = pieces();
    merge(db, 3, "2026-12-26T12:00:00Z", [modified(proof, 1, 0)]);
    expect(read(db).delivered.pulls.map((pull) => pull.number)).toEqual([1, 2]);
  });
});

describe("the experiment ID the merge read takes", () => {
  const idOf = (rows: readonly [string, string][], id = rows[0]?.[0] ?? "") => {
    const { db } = openModel(":memory:", migrations);
    for (const [index, [experiment, evidence]] of rows.entries())
      member(db, experiment, evidence, `s${index}`);
    return experimentIdOf(db, id);
  };

  test("an ID whose sessions all carry the launcher's experiment_path evidence is taken unchanged, also one with a double hyphen", () => {
    expect([
      idOf([["pine-two", launched]]),
      idOf([
        ["vlx--x86", launched],
        ["vlx--x86", launched],
      ]),
    ]).toEqual([
      { experimentId: "pine-two", reason: null },
      { experimentId: "vlx--x86", reason: null },
    ]);
  });

  test("an ID from a repository path has none, and the merges read unknown with a reason naming the missing launcher label", () => {
    const db = model({ cover: false });
    db.run("UPDATE experiment_memberships SET evidence = ? WHERE experiment_id = 'linux-exp-one'", [
      '["experiment_repository"]',
    ]);
    covered(db);
    const choice = experimentIdOf(db, "linux-exp-one");
    expect([choice.experimentId, choice.reason]).toEqual([
      null,
      expect.stringContaining("launcher label"),
    ]);
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain("launcher label");
  });

  test("an ID with mixed evidence has none", () => {
    expect(
      idOf([
        ["mixed-one", launched],
        ["mixed-one", '["experiment_repository"]'],
      ]).experimentId
    ).toBeNull();
  });

  test("an ID outside the launcher's rule has none, with a reason naming the rule", () => {
    const long = `a${"b".repeat(30)}`;
    expect([idOf([["a", launched]]), idOf([[long, launched]])]).toEqual([
      { experimentId: null, reason: expect.stringContaining("^[a-z][a-z0-9-]{1,29}$") },
      { experimentId: null, reason: expect.stringContaining("^[a-z][a-z0-9-]{1,29}$") },
    ]);
    expect(long).toHaveLength(31);
  });

  test("its control: an ID of 30 characters is taken", () => {
    const id = `a${"b".repeat(29)}`;
    expect(idOf([[id, launched]]).experimentId).toBe(id);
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
        repositoryId: 4001,
        runKey,
        sha: "d1",
        committedAt: "2026-12-25T12:00:00.000Z",
        kind: "proof",
        changedPaths: ["kernel/mm/Proof.lean"],
      },
    ]);
  });

  test("a confirmed direct push with no commit time is listed with its time unknown, and counts nothing", () => {
    const db = model();
    commit(db, "d3", "direct", null, [added("kernel/mm/Proof.lean", 0)]);
    const { delivered } = read(db);
    expect([
      counts(db),
      delivered.commits.map((change) => [change.sha, change.committedAt]),
    ]).toEqual([{ merges: 0, proofs: 0, proofChanges: 0, unknown: 0 }, [["d3", null]]]);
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
