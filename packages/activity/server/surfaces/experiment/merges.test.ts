import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { type Experiment, experimentSchema, type MergeKind } from "./contract";
import { migrations } from "./index";
import {
  answering,
  commitRow,
  coverage,
  mergeRow,
  project,
  proofDrop,
  type Raw,
  refreshed,
  counts as stepCounts,
  experiment as stepExperiment,
  model as stepModel,
} from "./merge-facts.fixture";
import { experimentIdOf, experimentIdsOf, type MergesRead, readMerges } from "./merges";
import {
  added,
  at,
  type Coverage,
  commit,
  copied,
  counts,
  covered,
  declarationFiles,
  experimentId,
  experiments,
  type File,
  from,
  generation,
  hour,
  launched,
  member,
  merge,
  model,
  modified,
  moved,
  prepared,
  proof,
  read,
  removed,
  renamed,
  repo,
  runKey,
  standalone,
  to,
  unknownCounts,
  word,
} from "./merges.fixture";

/** The evidence a session carries when a project issue's `experiment:<id>` label gives it. */
const labelled = '["issue_label"]';

describe("the kind of each merge, by the published rule", () => {
  const definition = (path: string, before: number, after: number): File => ({
    ...modified(path, before, after),
    declarationKind: "def",
  });
  const rule: { from: string; files: File[]; kind: MergeKind; evidence?: string }[] = [
    {
      from: "a renamed theorem with the same count changes a proof",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, 1)],
      kind: "proofChange",
    },
    {
      from: "a renamed theorem whose count falls adds a proof",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, 0)],
      kind: "proof",
    },
    {
      from: "a renamed theorem whose count rises changes a proof",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/b/F/Proof.lean", 1, 2)],
      kind: "proofChange",
    },
    {
      from: "a deleted theorem changes a proof",
      files: [removed("Linux/a/F/Proof.lean", 1)],
      kind: "proofChange",
    },
    {
      from: "a new theorem with no placeholder adds a proof",
      files: [added("Linux/a/F/Proof.lean", 0)],
      kind: "proof",
    },
    {
      from: "a new theorem with placeholders changes a proof",
      files: [added("Linux/a/F/Proof.lean", 2)],
      kind: "proofChange",
    },
    {
      from: "a rising placeholder count changes a proof",
      files: [modified("Linux/a/F/Proof.lean", 1, 2)],
      kind: "proofChange",
    },
    {
      from: "a theorem's count falls even when another theorem's count rises",
      files: [modified("Linux/a/F/Proof.lean", 1, 2), modified("Linux/a/G/Proof.lean", 1, 0)],
      kind: "proof",
    },
    {
      from: "an edit that leaves a theorem count unchanged changes a proof",
      files: [modified("Linux/a/F/Proof.lean", 1, 1)],
      kind: "proofChange",
    },
    {
      from: "one merge with several completed theorems adds one proof",
      files: ["A", "B", "C", "D", "E"].map((name) =>
        modified(`Linux/lantern-fixture/${name}/Proof.lean`, 1, 0)
      ),
      kind: "proof",
    },
    {
      from: "an edit to a complete theorem changes a proof",
      files: [modified("Linux/a/F/Proof.lean", 0, 0)],
      kind: "proofChange",
    },
    {
      from: "a missing count leaves the verdict unknown",
      files: [modified("Linux/lantern-fixture/tally/TernTally/Proof.lean", 1, null)],
      kind: "unknown",
    },
    {
      from: "a change limited to definitions adds no proof",
      files: [
        definition("Linux/a/F/Spec.lean", 1, 0),
        definition("Linux/a/F/Link.lean", 1, 0),
        definition("Linux/a/F/FactsF.lean", 1, 0),
      ],
      kind: "other",
    },
    {
      from: "a file named Proof.lean can contain only definitions",
      files: [definition("Linux/a/F/Proof.lean", 2, 0)],
      kind: "other",
    },
    {
      from: "a completed theorem in an ordinary Lean file adds a proof",
      files: [modified("Example/Facts.lean", 1, 0)],
      kind: "proof",
    },
    {
      from: "a theorem moved to a different path changes a proof",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/a/F/Old.lean", 0, 0)],
      kind: "proofChange",
    },
    {
      from: "a rename outside the proof language only needs its old-side count",
      files: [renamed("Linux/a/F/Proof.lean", "Linux/a/F/Old.txt", 1, null)],
      kind: "proofChange",
    },
    {
      from: "a theorem with no placeholder can be introduced as a file is renamed",
      files: [
        {
          ...renamed("Linux/a/F/Draft.lean", "Linux/a/F/Proof.lean", 0, 0),
          declarations: [{ side: "after", kind: "theorem", name: "Sample.newProof", count: 0 }],
        },
      ],
      kind: "proof",
    },
    {
      from: "a copy that introduces a complete theorem adds a proof",
      files: [
        {
          ...copied("Linux/a/F/Proof.lean", "Linux/a/G/Proof.lean", 0, 0),
          declarations: [
            { side: "before", kind: "theorem", name: "Sample.original", count: 0 },
            { side: "after", kind: "theorem", name: "Sample.copy", count: 0 },
          ],
        },
      ],
      kind: "proof",
    },
    {
      from: "a copy carrying a theorem with placeholders changes a proof",
      files: [copied("Linux/a/F/Proof.lean", "Linux/a/G/Proof.lean", 2, 2)],
      kind: "proofChange",
    },
    {
      from: "a deleted theorem with no count is unknown",
      files: [removed("Linux/a/F/Proof.lean", null)],
      kind: "unknown",
    },
    {
      from: "a complete diff with no Lean or Rocq file has no proof",
      files: [],
      kind: "other",
      evidence: "no_lean_or_rocq_file",
    },
    {
      from: "a comparison that supplies no file evidence is unknown",
      files: [],
      kind: "unknown",
      evidence: "declarations_incomplete",
    },
    {
      from: "an unread proof file leaves the verdict unknown",
      files: [{ ...modified("Linux/a/F/Proof.lean", 1, 0), complete: 0 }],
      kind: "unknown",
    },
    {
      from: "a diff that claims complete declaration evidence without a file is unknown",
      files: [],
      kind: "unknown",
      evidence: "declarations_complete",
    },
    {
      from: "a diff that claims no Lean or Rocq file but lists one is unknown",
      files: [modified("Linux/a/F/Proof.lean", 1, 0)],
      kind: "unknown",
      evidence: "no_lean_or_rocq_file",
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
    test(`${clause}: kind ${kind}`, async () => {
      const row = mergeRow("rule", 1, "2026-12-25 10:00:00.000", {
        evidence: evidence ?? "declarations_complete",
        files: declarationFiles(list),
      });
      using db = stepModel();
      const delivered = await refreshed(
        db,
        answering({ [stepExperiment]: [coverage(), row] }).store
      );
      expect(delivered.pulls.map((pull) => pull.kind)).toEqual([kind]);
    });

  test("a delivered proof counts once, however many proof files it lowers", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [
      modified("orchard/lantern/Proof.lean", 1, 0),
      modified("orchard/quartz/Proof.lean", 2, 0),
      modified("orchard/fern/Proof.lean", 0, 1),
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
        renamed("orchard/ivy/Proof.lean", "orchard/lantern/Proof.lean", 1, 0),
        removed("orchard/elm/Proof.lean", 0),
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
        changedPaths: [
          { path: "orchard/elm/Proof.lean", reason: null },
          { path: "orchard/lantern/Proof.lean", reason: null },
        ],
      },
    ]);
  });

  test("each changed file carries the provider's reason when unread, none when read, and the API's fallback when the reason is missing or empty", async () => {
    const proofFile = (path: string, complete: number) => ({
      ...proofDrop[0],
      old_path: path,
      new_path: path,
      before_count: complete ? proofDrop[0].before_count : null,
      after_count: complete ? proofDrop[0].after_count : null,
      declarations: complete ? proofDrop[0].declarations : [],
      complete,
    });
    const { store } = answering({
      [stepExperiment]: [
        coverage(),
        mergeRow("with-paths", 7, "2026-12-25 10:00:00.000", {
          evidence: "declarations_incomplete",
          files: [
            { ...proofFile("a/Proof.lean", 0), reason: "rule could not parse the header" },
            { ...proofFile("b/Proof.lean", 1), reason: "stale text" },
            proofFile("c/Proof.lean", 0),
            { ...proofFile("d/Proof.lean", 0), reason: "" },
          ],
        }),
        mergeRow("without-paths", 8, "2026-12-25 11:00:00.000", {
          evidence: "declarations_incomplete",
          files: [],
        }),
        {
          ...commitRow("removed-path", "direct", "2026-12-25 12:00:00.000"),
          evidence: "declarations_incomplete",
          files: [
            {
              ...proofFile("e/Proof.lean", 0),
              new_path: "",
              status: "deleted",
              after_count: null,
              reason: "file removed before read",
            },
          ],
        },
      ],
    });
    using db = stepModel();
    const { pulls, commits } = await refreshed(db, store);
    expect(
      pulls.map(({ number, changedPaths }) => [
        number,
        changedPaths?.map(({ path }) => path) ?? null,
      ])
    ).toEqual([
      [7, ["a/Proof.lean", "b/Proof.lean", "c/Proof.lean", "d/Proof.lean"]],
      [8, null],
    ]);
    const reasons = pulls[0]?.changedPaths?.map(({ reason }) => reason);
    // The Experiment API specifies the exact fallback for missing file reasons.
    expect(reasons).toEqual([
      "rule could not parse the header",
      null,
      "the merge facts give no reason for this file",
      "the merge facts give no reason for this file",
    ]);
    expect(commits.map(({ sha, changedPaths }) => [sha, changedPaths])).toEqual([
      ["removed-path", [{ path: "e/Proof.lean", reason: "file removed before read" }]],
    ]);
  });

  test("merges whose evidence is not complete leave the counts unknown, and the merge count known", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified("orchard/lantern/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", [], { evidence: "declarations_incomplete" });
    merge(db, 3, "2026-12-25T12:00:00Z", [modified("orchard/quartz/Proof.lean", 1, null)]);
    expect(counts(db)).toEqual({ merges: 3, proofs: null, proofChanges: null, unknown: 2 });
    expect(read(db).delivered.pulls.map((pull) => pull.kind)).toEqual([
      "proof",
      "unknown",
      "unknown",
    ]);
  });

  test("each UTC day counts its own merges, and a day with an unknown merge shows no proof count", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified("orchard/lantern/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T20:00:00Z", [modified("orchard/quartz/Proof.lean", 0, 0)]);
    merge(db, 3, "2026-12-26T09:00:00Z", []);
    merge(db, 4, "2026-12-26T10:00:00Z", [], { evidence: "declarations_incomplete" });
    expect(read(db).delivered.days).toEqual([
      { day: "2026-12-25T00:00:00.000Z", merges: 2, proofs: 1, proofChanges: 1 },
      { day: "2026-12-26T00:00:00.000Z", merges: 2, proofs: null, proofChanges: null },
    ]);
  });

  test("a merge of another experiment's answer, or outside the window, is not counted", () => {
    const db = model();
    const two = { experiment: "spruce-two", repositoryId: 4002 };
    covered(db, { ...two, coverageRepo: "acme/linux-exp-spruce-two" });
    merge(db, 1, from, [modified(proof, 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", [modified(proof, 1, 0)], {
      ...two,
      factRepo: "acme/linux-exp-spruce-two",
    });
    merge(db, 3, from - 1, [modified(proof, 1, 0)]);
    merge(db, 4, to, [modified(proof, 1, 0)]);
    const { delivered } = read(db);
    expect([delivered.merges, delivered.pulls.map((pull) => pull.number)]).toEqual([1, [1]]);
  });
});

describe("merges whose attribution the facts do not settle", () => {
  const twoPullNumbers = () => {
    using db = model();
    covered(db, { experiment: "spruce-two" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 8, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], {
      sha: "m1",
      experiment: "spruce-two",
    });
    return read(db, ["linux-exp-one", "spruce-two"]).delivered;
  };

  test("a merge with no positive pull request number has kind unknown, and the counts it is in are unknown", () => {
    const db = model();
    merge(db, null, at("2026-12-25T10:00:00Z"), [modified(proof, 1, 0)], {
      sha: "abc",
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

  for (const [state, mergedAt] of [
    ["no merge time", null],
    ["two merge times", ["2026-12-25T11:00:00Z", "2026-12-25T12:00:00Z"]],
  ] as const)
    test(`a merge with ${state} could fall in any period, so every count of every window is unknown`, () => {
      const db = model();
      merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
      merge(db, 2, mergedAt, [modified(proof, 1, 0)]);
      expect(counts(db)).toEqual(unknownCounts);
      expect(read(db).delivered.reason).not.toBeNull();
    });

  test("one merge revision that two experiments name with two pull request numbers is a merge of unknown kind", () => {
    expect(twoPullNumbers()).toMatchObject({
      merges: 1,
      proofs: null,
      proofChanges: null,
      unknown: 1,
    });
  });

  test("one merge revision that two segments name with two merge times leaves every count unknown", () => {
    const db = model();
    covered(db, { coverageRepo: "acme/old-name" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 7, "2026-12-25T11:00:00Z", [modified(proof, 1, 0)], {
      sha: "m1",
      factRepo: "acme/old-name",
    });
    expect(counts(db)).toEqual(unknownCounts);
    const one = read(db).delivered.reason;
    expect(one).toMatch(standalone(1));
    expect(one).not.toBe(twoPullNumbers().reason);

    using undated = model();
    merge(undated, 11, null, [modified(proof, 1, 0)]);
    merge(undated, 12, null, [modified(proof, 1, 0)]);
    undated.run(
      `UPDATE experiment_merge_facts SET attribution = 'matched'
       WHERE kind = 'merge' AND sha IN ('sha-11', 'sha-12')`
    );
    expect(counts(undated)).toEqual(unknownCounts);
    const two = read(undated).delivered.reason;
    expect(two).toMatch(standalone(2));
    expect(two).not.toMatch(standalone(1));
  });
});

describe("the reason a merge's kind is unknown names its gap", () => {
  const cases = [
    {
      add: (db: Database, n: number) =>
        merge(db, null, from + n * 60_000, [modified(proof, 1, 0)], {
          sha: `a${n}`,
        }),
      single: { attribution: 1, count: 0, files: 0, fit: 0, unresolved: 0 },
    },
    {
      add: (db: Database, n: number) => merge(db, n, from + n * 60_000, [modified(proof, 1, null)]),
      single: { attribution: 0, count: 1, files: 0, fit: 0, unresolved: 0 },
    },
    {
      add: (db: Database, n: number) =>
        merge(db, n, from + n * 60_000, [modified(proof, 1, 0)], {
          evidence: "declarations_incomplete",
        }),
      single: { attribution: 0, count: 0, files: 1, fit: 0, unresolved: 0 },
    },
    {
      add: (db: Database, n: number) =>
        merge(db, n, from + n * 60_000, [moved("added")("Old.lean", "x/Proof.lean", null, 0)]),
      single: { attribution: 0, count: 0, files: 0, fit: 1, unresolved: 0 },
    },
  ];

  test("each gap alone gives its own cause and a distinct reason", () => {
    const reasons = cases.map(({ add, single }) => {
      using db = model();
      add(db, 1);
      const { delivered, gaps } = read(db);
      expect(gaps).toEqual(single);
      expect(delivered.reason).toMatch(standalone(1));
      return delivered.reason;
    });
    expect(new Set(reasons).size).toBe(4);
  });

  test("the reason counts the merges of each gap", () => {
    using db = model();
    let n = 0;
    cases.forEach(({ add }, index) => {
      for (let copy = 0; copy <= index; copy += 1) add(db, ++n);
    });
    const { delivered, gaps } = read(db);
    expect(delivered.unknown).toBe(10);
    expect(gaps).toEqual({ attribution: 1, count: 2, files: 3, fit: 4, unresolved: 0 });
    for (const count of [1, 2, 3, 4]) expect(delivered.reason).toMatch(standalone(count));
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
    expect(counts(db, ["linux-exp-one", "spruce-two"])).toEqual(unknownCounts);
    covered(db, { experiment: "spruce-two", coverageRepo: "acme/linux-exp-spruce-two" });
    expect(counts(db, ["linux-exp-one", "spruce-two"]).merges).toBe(0);
  });

  test.each(["partial", "waiting", null])(
    "a coverage state other than complete (%p) is unknown, with the coverage row's own reason",
    (state) => {
      const db = model({ cover: false });
      covered(db, { state, reason: "the walk stopped at a rewritten base" });
      expect(counts(db)).toEqual(unknownCounts);
      expect(read(db).delivered.reason).toContain("the walk stopped at a rewritten base");
    }
  );

  test("an answer with no coverage row names no source for the experiment: the merges are unknown, and no source is disclosed", () => {
    const db = model({ cover: false });
    covered(db, { row: false });
    const { delivered } = read(db);
    expect(counts(db)).toEqual(unknownCounts);
    for (const part of [experimentId, "24 Dec, 00:00 UTC", "27 Dec, 01:00 UTC"])
      expect(delivered.reason).toContain(part);
    expect(delivered).toMatchObject({ repositories: [], pulls: [], days: [], commits: [] });
  });

  test("an experiment never read is unknown, with a reason that names it", () => {
    const db = model({ cover: false });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toContain(experimentId);
  });

  test("short coverage with no supplied reason still explains why the merge counts are unknown", () => {
    using db = model({ cover: false });
    covered(db, { coveredUntil: to - 1 });
    const short = read(db);
    expect(counts(db)).toEqual(unknownCounts);
    expect(short.delivered.reason).toMatch(/\S/);
    expect(short.source.reason).toBe(short.delivered.reason);
    covered(db, { coveredUntil: to });
    expect(counts(db)).toEqual({ merges: 0, proofs: 0, proofChanges: 0, unknown: 0 });
    expect(read(db).delivered.reason).toBeNull();
    expect(read(db).source.reason).toBeNull();
  });

  test("an inconsistent piece is rejected and named at its own bounds, distinct from an absent piece", () => {
    using db = model({ cover: false });
    const absent = read(db);
    expect(counts(db)).toEqual(unknownCounts);
    const since = from - hour;
    const until = to + 2 * hour;
    covered(db, { since, until, consistent: 0 });
    const inconsistent = read(db);
    expect(counts(db)).toEqual(unknownCounts);
    expect(inconsistent.delivered).toMatchObject({
      repositories: [],
      pulls: [],
      days: [],
      commits: [],
    });
    expect(inconsistent.delivered.reason).toContain(experimentId);
    expect(inconsistent.delivered.reason).not.toBe(absent.delivered.reason);
    expect(inconsistent.source).toMatchObject({
      observedAt: "2026-12-27T00:00:00.000Z",
      version: null,
      publishedAt: null,
    });
    for (const part of [experimentId, "24 Dec, 23:00 UTC", "27 Dec, 02:00 UTC"]) {
      expect(inconsistent.source.reason).toContain(part);
    }
    expect(inconsistent.source.reason).not.toBe(absent.source.reason);
    covered(db, { since, until });
    const valid = read(db);
    expect(counts(db)).toEqual({ merges: 0, proofs: 0, proofChanges: 0, unknown: 0 });
    expect(valid.delivered.repositories).toEqual([{ repo, repositoryId: 4001, runKey }]);
    expect(valid.delivered.reason).toBeNull();
    expect(valid.source).toEqual({
      observedAt: "2026-12-27T00:00:00.000Z",
      version: "v1",
      publishedAt: "2026-12-27T00:00:00.000Z",
      reason: null,
    });
  });

  test.each([
    { since: from + hour, until: to + hour, bounds: ["25 Dec, 01:00 UTC", "27 Dec, 01:00 UTC"] },
    { since: from, until: to - hour, bounds: ["25 Dec, 00:00 UTC", "26 Dec, 23:00 UTC"] },
  ])(
    "a requested piece that cuts off one window edge leaves counts unknown and names its period",
    ({ since, until, bounds }) => {
      using db = model({ cover: false });
      covered(db, { since, until });
      expect(counts(db)).toEqual(unknownCounts);
      for (const part of [experimentId, ...bounds])
        expect(read(db).delivered.reason).toContain(part);
    }
  );

  test("a known merge with incomplete proof-file evidence is a merge of unknown kind, never an absent merge", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [], { evidence: "declarations_incomplete" });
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
    covered(db, { experiment: "spruce-two" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], {
      sha: "m1",
      experiment: "spruce-two",
    });
    expect(counts(db, ["linux-exp-one", "spruce-two"])).toEqual({
      merges: 1,
      proofs: 1,
      proofChanges: 0,
      unknown: 0,
    });
  });

  test("its control: two revisions of one repository are two merges", () => {
    const db = model();
    covered(db, { experiment: "spruce-two" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 8, "2026-12-25T11:00:00Z", [modified(proof, 1, 0)], {
      sha: "m2",
      experiment: "spruce-two",
    });
    expect(counts(db, ["linux-exp-one", "spruce-two"]).merges).toBe(2);
  });
});

describe("one pull request that the facts give two merge revisions", () => {
  const midday = at("2026-12-26T12:00:00Z");
  const comparison = "maple-trial";
  const both = [experimentId, comparison];
  const files = [modified(proof, 1, 0)];
  type Place = (db: Database, second: number) => { scope: string[]; times: number[] };
  const placements: Record<string, Place> = {
    "in one answer, on one day": (db, second) => {
      const times = [at("2026-12-25T10:00:00Z"), at("2026-12-25T11:00:00Z")];
      covered(db);
      merge(db, 7, times[0] ?? 0, files, { sha: "m1" });
      merge(db, second, times[1] ?? 0, files, { sha: "m2" });
      return { scope: experiments, times };
    },
    "in one answer, on two days": (db, second) => {
      const times = [at("2026-12-25T10:00:00Z"), at("2026-12-26T10:00:00Z")];
      covered(db);
      merge(db, 7, times[0] ?? 0, files, { sha: "m1" });
      merge(db, second, times[1] ?? 0, files, { sha: "m2" });
      return { scope: experiments, times };
    },
    "one in the window and one after it": (db, second) => {
      const times = [at("2026-12-26T23:00:00Z"), to + 30 * 60_000];
      covered(db);
      merge(db, 7, times[0] ?? 0, files, { sha: "m1" });
      merge(db, second, times[1] ?? 0, files, { sha: "m2" });
      return { scope: experiments, times };
    },
    "in two pieces of one read": (db, second) => {
      const times = [midday - hour, midday + hour];
      covered(db, { until: midday, coveredUntil: midday });
      covered(db, { since: midday, coveredFrom: midday });
      merge(db, 7, times[0] ?? 0, files, { sha: "m1" });
      merge(db, second, times[1] ?? 0, files, { sha: "m2", since: midday });
      return { scope: experiments, times };
    },
    "in two experiments of the scope": (db, second) => {
      const times = [at("2026-12-25T10:00:00Z"), at("2026-12-25T11:00:00Z")];
      covered(db);
      member(db, comparison);
      covered(db, { experiment: comparison });
      merge(db, 7, times[0] ?? 0, files, { sha: "m1" });
      merge(db, second, times[1] ?? 0, files, { sha: "m2", experiment: comparison });
      return { scope: both, times };
    },
  };

  for (const [placement, place] of Object.entries(placements)) {
    test(`${placement}: the merges of the window are unknown, no day shows a count, and the reason names the pull request`, () => {
      const db = model({ cover: false });
      const { scope } = place(db, 7);
      const { delivered } = read(db, scope);
      expect(counts(db, scope)).toEqual(unknownCounts);
      expect([delivered.days, delivered.pulls]).toEqual([[], []]);
      expect([delivered.reason?.includes(repo), word(7).test(delivered.reason ?? "")]).toEqual([
        true,
        true,
      ]);
    });

    test(`its control, ${placement}: two pull requests, each with its own revision, count each revision in the window once`, () => {
      const db = model({ cover: false });
      const { scope, times } = place(db, 8);
      const inWindow = times.filter((time) => time >= from && time < to).length;
      expect({ ...counts(db, scope), reason: read(db, scope).delivered.reason }).toEqual({
        merges: inWindow,
        proofs: inWindow,
        proofChanges: 0,
        unknown: 0,
        reason: null,
      });
    });
  }

  test("its control: one revision that two overlapping pieces both name counts once", () => {
    const db = model({ cover: false });
    covered(db, { until: midday + hour, coveredUntil: midday + hour });
    covered(db, { since: midday, coveredFrom: midday });
    merge(db, 7, midday + 30 * 60_000, files, { sha: "m1" });
    merge(db, 7, midday + 30 * 60_000, files, { sha: "m1", since: midday });
    expect({ ...counts(db), reason: read(db).delivered.reason }).toEqual({
      merges: 1,
      proofs: 1,
      proofChanges: 0,
      unknown: 0,
      reason: null,
    });
  });

  describe("a revision that the facts give two pull requests, one of which another revision has", () => {
    const first = at("2026-12-25T10:00:00Z");
    const second = at("2026-12-25T11:00:00Z");
    type Name = (db: Database, one: number | null, other: number | null) => string[];
    const namings: Record<string, Name> = {
      "across two experiments": (db, one, other) => {
        covered(db);
        member(db, comparison);
        covered(db, { experiment: comparison });
        merge(db, one, first, files, { sha: "m1" });
        merge(db, other, first, files, {
          sha: "m1",
          experiment: comparison,
        });
        return both;
      },
      "across two segments of one answer": (db, one, other) => {
        covered(db);
        covered(db, { coverageRepo: "acme/old-name" });
        merge(db, one, first, files, { sha: "m1" });
        merge(db, other, first, files, {
          sha: "m1",
          factRepo: "acme/old-name",
        });
        return experiments;
      },
    };

    for (const [naming, name] of Object.entries(namings)) {
      for (const other of [8, null])
        test(`${naming}, 7 and ${other ?? "no number"} on one revision, 7 on another: the merges of the window are unknown, and the reason names pull request 7`, () => {
          const db = model({ cover: false });
          const scope = name(db, 7, other);
          merge(db, 7, second, files, { sha: "m2" });
          const { delivered } = read(db, scope);
          const reason = delivered.reason ?? "";
          expect(counts(db, scope)).toEqual(unknownCounts);
          expect([delivered.days, delivered.pulls]).toEqual([[], []]);
          expect([reason.includes(repo), word(7).test(reason)]).toEqual([true, true]);
        });

      test(`its control, ${naming}: 8 and 9 on one revision, 7 on another, are two merges, the first of unknown kind`, () => {
        const db = model({ cover: false });
        const scope = name(db, 8, 9);
        merge(db, 7, second, files, { sha: "m2" });
        expect(counts(db, scope)).toEqual({
          merges: 2,
          proofs: null,
          proofChanges: null,
          unknown: 1,
        });
      });
    }

    test("its control: 7 named in two places and 8 in a third on one revision, and no other revision, is one merge of unknown kind", () => {
      const db = model({ cover: false });
      covered(db);
      covered(db, { coverageRepo: "acme/old-name" });
      member(db, comparison);
      covered(db, { experiment: comparison });
      merge(db, 7, first, files, { sha: "m1" });
      merge(db, 7, first, files, { sha: "m1", experiment: comparison });
      merge(db, 8, first, files, { sha: "m1", factRepo: "acme/old-name" });
      expect(counts(db, both)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 1 });
    });

    test("its control: two revisions with no pull request number are two merges of unknown kind", () => {
      const db = model({ cover: false });
      covered(db);
      merge(db, null, first, files, { sha: "m1" });
      merge(db, null, second, files, { sha: "m2" });
      expect(counts(db)).toEqual({ merges: 2, proofs: null, proofChanges: null, unknown: 2 });
    });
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

  test.each([{ version: "v2" }, { key: "one-launch-2" }, { runAt: to + hour }])(
    "pieces with distinct publication versions, run keys or instants leave merges unknown even though both were read",
    (second) => {
      using db = pieces(second);
      const { delivered, source } = read(db);
      expect(counts(db)).toEqual(unknownCounts);
      expect(delivered).toMatchObject({ repositories: [], pulls: [], days: [], commits: [] });
      expect(delivered.reason).toContain(experimentId);
      expect(source).toMatchObject({
        version: second.version ?? "v1",
        publishedAt: "2026-12-27T00:00:00.000Z",
      });
    }
  );

  test("a merge counts only in the piece that holds its merge time", () => {
    const db = pieces();
    merge(db, 3, "2026-12-26T12:00:00Z", [modified(proof, 1, 0)]);
    expect(read(db).delivered.pulls.map((pull) => pull.number)).toEqual([1, 2]);
  });
});

describe("the pieces of a read hold the window only with no hole between them", () => {
  const split = from + 24 * hour;
  const zero = { merges: 0, proofs: 0, proofChanges: 0, unknown: 0 };
  const pieces = (firstUntil: number, secondSince: number, secondUntil = to + hour) => {
    const db = model({ cover: false });
    covered(db, { until: firstUntil, coveredUntil: firstUntil });
    covered(db, {
      since: secondSince,
      until: secondUntil,
      coveredFrom: secondSince,
      coveredUntil: secondUntil,
    });
    return db;
  };
  const cases: [string, number, number, number | undefined, boolean][] = [
    ["a missing middle hour", split, split + hour, undefined, false],
    ["a missing millisecond", split, split + 1, undefined, false],
    ["a hole from the window's start", from, from + hour, undefined, false],
    ["a hole up to the window's end", to - hour, to, undefined, false],
    ["pieces that meet exactly", split, split, undefined, true],
    ["pieces that overlap", split + hour, split, undefined, true],
    ["a hole that ends at the window's start", from - hour, from, undefined, true],
    ["a hole that starts at the window's end", to, to + hour, to + 2 * hour, true],
  ];

  for (const [name, firstUntil, secondSince, secondUntil, held] of cases)
    test(`${name}, with no merge: ${held ? "the window is covered, 0" : "unknown, with a reason naming the experiment"}`, () => {
      const db = pieces(firstUntil, secondSince, secondUntil);
      expect(counts(db)).toEqual(held ? zero : unknownCounts);
      expect(read(db).delivered.reason?.includes(experimentId) ?? false).toBe(!held);
    });

  test("a missing middle hour between two pieces that each hold a merge is unknown", () => {
    const db = pieces(split, split + hour);
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    merge(db, 2, "2026-12-26T10:00:00Z", [modified(proof, 1, 0)], { since: split + hour });
    expect(counts(db)).toEqual(unknownCounts);
  });

  test("its control: the same merges in pieces that meet exactly are two merges", () => {
    const db = pieces(split, split);
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    merge(db, 2, "2026-12-26T10:00:00Z", [modified(proof, 1, 0)], { since: split });
    expect(counts(db)).toEqual({ merges: 2, proofs: 2, proofChanges: 0, unknown: 0 });
  });
});

describe("a kept row whose repository ID is not positive, as an older step stored it", () => {
  const fits = (delivered: Experiment["delivered"]) =>
    experimentSchema.shape.delivered.safeParse(delivered).success;

  for (const id of [null, 0]) {
    test(`a coverage row with repository ID ${id} makes the merges unknown with a reason, and the answer fits the contract`, () => {
      const db = model({ cover: false });
      covered(db, { repositoryId: id });
      const { delivered } = read(db);
      expect([counts(db), delivered.reason?.includes(experimentId), fits(delivered)]).toEqual([
        unknownCounts,
        true,
        true,
      ]);
    });

    test(`a merge row with repository ID ${id} makes the merges unknown with a reason, and the answer fits the contract`, () => {
      const db = model();
      merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
      db.run(
        `UPDATE experiment_merge_facts
         SET repository_id = ?1, segment = json_set(segment, '$[0]', ?1)
         WHERE kind = 'merge' AND sha = 'sha-1'`,
        [id]
      );
      db.run(
        `UPDATE experiment_merge_files SET segment = json_set(segment, '$[0]', ?)
         WHERE kind = 'merge' AND sha = 'sha-1'`,
        [id]
      );
      const { delivered } = read(db);
      expect([counts(db), delivered.reason?.includes(experimentId), fits(delivered)]).toEqual([
        unknownCounts,
        true,
        true,
      ]);
    });
  }

  test("its control: the same rows with a positive ID are one known merge, and the answer fits the contract", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { repositoryId: 4001 });
    expect([counts(db), fits(read(db).delivered)]).toEqual([
      { merges: 1, proofs: 1, proofChanges: 0, unknown: 0 },
      true,
    ]);
  });
});

describe("the order of the reasons of one answer, and of its sources", () => {
  test("each source with no coverage comes first, by repository, before a covered source's own reason", () => {
    const db = model({ cover: false });
    covered(db, { state: "partial", reason: "the walk stopped at a rewritten base" });
    merge(db, 1, "2026-12-25T10:00:00Z", [], { factRepo: "acme/b-helper", repositoryId: 4003 });
    merge(db, 2, "2026-12-25T11:00:00Z", [], { factRepo: "acme/a-helper", repositoryId: 4004 });
    const reason = read(db).delivered.reason ?? "";
    const places = ["acme/a-helper", "acme/b-helper", "the walk stopped"].map((part) =>
      reason.indexOf(part)
    );
    expect(places.every((place) => place >= 0)).toBe(true);
    expect([...places].sort((a, b) => a - b)).toEqual(places);
  });

  test("the sources are listed once each, by repository, then ID, then run key", () => {
    const db = model({ cover: false });
    member(db, "linux-exp-three");
    const source = (experiment: string, coverageRepo: string, repositoryId: number, key: string) =>
      covered(db, { experiment, coverageRepo, repositoryId, key });
    source("linux-exp-three", "acme/b", 4002, "k-1");
    source("linux-exp-three", "acme/b", 4001, "k-1");
    source("spruce-two", "acme/b", 4001, "k-2");
    source("linux-exp-one", "acme/b", 4001, "k-1");
    source("linux-exp-one", "acme/a", 4003, "k-1");
    const { delivered } = read(db, ["linux-exp-one", "spruce-two", "linux-exp-three"]);
    expect([delivered.merges, delivered.repositories]).toEqual([
      0,
      [
        { repo: "acme/a", repositoryId: 4003, runKey: "k-1" },
        { repo: "acme/b", repositoryId: 4001, runKey: "k-1" },
        { repo: "acme/b", repositoryId: 4001, runKey: "k-2" },
        { repo: "acme/b", repositoryId: 4002, runKey: "k-1" },
      ],
    ]);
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
        ["exp--fixture", launched],
        ["exp--fixture", launched],
      ]),
    ]).toEqual([
      { experimentId: "pine-two", reason: null },
      { experimentId: "exp--fixture", reason: null },
    ]);
  });

  test("an ID from a repository path has none, and the merges read unknown with a reason naming the missing launcher label", () => {
    const db = model({ cover: false });
    db.run("UPDATE experiment_memberships SET evidence = ? WHERE experiment_id = 'linux-exp-one'", [
      '["experiment_repository"]',
    ]);
    covered(db);
    const choice = experimentIdOf(db, "linux-exp-one");
    expect(choice.experimentId).toBeNull();
    expect(choice.reason ?? "").toContain("linux-exp-one");
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).toBe(choice.reason);
  });

  test("an ID with mixed evidence has none", () => {
    expect(
      idOf([
        ["mixed-one", launched],
        ["mixed-one", '["experiment_repository"]'],
      ]).experimentId
    ).toBeNull();
  });

  test("the launcher's experiment tag is a launcher label, alone or beside its path", () => {
    const tagged = '["experiment_tag"]';
    expect([
      idOf([["cedar-two", tagged]]),
      idOf([
        ["cedar-two", launched],
        ["cedar-two", tagged],
      ]),
      idOf([
        ["cedar-two", tagged],
        ["cedar-two", '["experiment_repository"]'],
      ]).experimentId,
    ]).toEqual([
      { experimentId: "cedar-two", reason: null },
      { experimentId: "cedar-two", reason: null },
      null,
    ]);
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

  test("a project label's key whose sessions all carry the label's issue_label evidence takes the label's experiment ID", () => {
    expect(
      idOf([
        ["ACME/experiment:exp-a", labelled],
        ["ACME/experiment:exp-a", labelled],
      ])
    ).toEqual({ experimentId: "exp-a", reason: null });
  });

  test("its control: a label's key with the launcher's evidence, or an ID with a label's evidence, has none, each with a reason naming it", () => {
    expect([
      idOf([["ACME/experiment:exp-a", launched]]),
      idOf([["exp-a", labelled]]),
      idOf([
        ["ACME/experiment:exp-a", labelled],
        ["ACME/experiment:exp-a", launched],
      ]),
    ]).toEqual([
      { experimentId: null, reason: expect.stringContaining("ACME/experiment:exp-a") },
      { experimentId: null, reason: expect.stringContaining("exp-a") },
      { experimentId: null, reason: expect.stringContaining("ACME/experiment:exp-a") },
    ]);
  });
});

describe("the experiments a project's scoped reads are asked for", () => {
  // A launch tied to its project's label is one experiment under two keys of the read model.
  const keys = [
    ["exp-a", launched],
    ["ACME/experiment:exp-a", labelled],
    ["OTHER/experiment:exp-b", labelled],
  ] as const;

  test("a launcher's ID and its project's label of the same ID are one experiment, and another project's label is not read", () => {
    const db = stepModel(keys);
    expect([experimentIdsOf(db, "ACME"), experimentIdsOf(db, "OTHER")]).toEqual([
      ["exp-a"],
      ["exp-a", "exp-b"],
    ]);
  });

  test("a merge facts refresh asks for that experiment once for each piece, keeps one read of each piece, and the label's item reads its merges", async () => {
    const db = stepModel(keys);
    const asked = { project: "ACME", experimentId: "exp-a" };
    const { reads, store } = answering({
      "exp-a": [coverage(asked), mergeRow("m1", 7, "2026-12-25 10:00:00.000", asked)],
    });
    const delivered = await refreshed(db, store, {
      scope: ["ACME/experiment:exp-a"],
      requestedProject: "ACME",
    });
    const pieces = reads.map(({ params }) => `${params.experiment_id} ${params.since}`);
    expect({
      asked: [...new Set(reads.map(({ params }) => params.experiment_id))],
      repeated: pieces.length - new Set(pieces).size,
      kept: db
        .query("SELECT experiment_id AS id, count(*) AS n FROM experiment_merge_reads GROUP BY id")
        .all(),
      counts: stepCounts(delivered),
    }).toEqual({
      asked: ["exp-a"],
      repeated: 0,
      kept: [{ id: "exp-a", n: reads.length }],
      counts: { merges: 1, proofs: 1, unknown: 0 },
    });
  });
});

describe("commits pushed outside a pull request", () => {
  test("a direct push that adds a proof file is listed as a change outside a pull request, and is not counted", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)]);
    commit(db, "d1", "direct", "2026-12-25T12:00:00Z", [added("orchard/quartz/Proof.lean", 0)]);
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
        changedPaths: [{ path: "orchard/quartz/Proof.lean", reason: null }],
      },
    ]);
  });

  test("an undated direct push from older facts counts nothing", () => {
    const db = model();
    commit(db, "d3", "direct", null, [added("orchard/quartz/Proof.lean", 0)]);
    db.run(
      `UPDATE experiment_merge_facts
       SET evidence = 'complete', comparison = NULL, declaration_kind = NULL, declaration_gap = NULL
       WHERE kind = 'commit' AND sha = 'd3'`
    );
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
    commit(db, "u1", "conflict", "2026-12-25T12:00:00Z", [
      modified("orchard/quartz/Proof.lean", 1, 0),
    ]);
    const one = read(db);
    expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 0 });
    expect(one.gaps.unresolved).toBe(1);
    expect(one.delivered.reason).toMatch(standalone(1));
    expect(one.delivered.commits).toEqual([]);

    commit(db, "u2", "conflict", "2026-12-25T13:00:00Z", [
      modified("orchard/quartz/Proof.lean", 1, 0),
    ]);
    const two = read(db);
    expect(counts(db)).toEqual({ merges: 1, proofs: null, proofChanges: null, unknown: 0 });
    expect(two.gaps.unresolved).toBe(2);
    expect(two.delivered.reason).toMatch(standalone(2));
    expect(two.delivered.reason).not.toMatch(standalone(1));
    expect(two.delivered.commits).toEqual([]);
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
    commit(db, "n1", "none", "2026-12-25T12:00:00Z", [added("orchard/quartz/Proof.lean", 0)]);
    const { delivered } = read(db);
    expect([delivered.merges, delivered.proofs, delivered.commits]).toEqual([0, null, []]);
  });

  test("an unresolved commit whose evidence is not complete may touch a proof file, so the proofs are unknown", () => {
    const db = model();
    commit(db, "n2", "none", "2026-12-25T12:00:00Z", [], "declarations_incomplete");
    expect(read(db).delivered.proofs).toBeNull();
  });

  test("an unresolved commit outside the window has no effect on its proofs", () => {
    const db = model();
    commit(db, "n3", "none", "2026-12-27T00:00:00Z", [added("orchard/quartz/Proof.lean", 0)]);
    expect(read(db).delivered.proofs).toBe(0);
  });
});

describe("the age of the merges the page shows", () => {
  const iso = (ms: number) => new Date(ms).toISOString();
  const olderIso = "2026-12-26T14:00:00.000Z";
  const newerIso = "2026-12-26T20:00:00.000Z";
  const older = at(olderIso);
  const newer = at(newerIso);

  test("a facts read of this data set is current: the read's own time, the publication and the publication's own time", () => {
    const db = model({ cover: false });
    covered(db, { version: "p-old", runAt: older });
    expect(read(db).source).toEqual({
      observedAt: iso(to),
      version: "p-old",
      publishedAt: iso(older),
      reason: null,
    });
  });

  test("a newer read of the same publication moves the read's time and keeps the publication and its time", () => {
    const db = model({ cover: false });
    covered(db, { version: "p-old", runAt: older });
    const first = read(db).source;
    prepared(db, generation, to + hour);
    const second = read(db).source;
    expect([first.observedAt, second.observedAt]).toEqual([iso(to), iso(to + hour)]);
    expect([first.version, first.publishedAt]).toEqual(["p-old", iso(older)]);
    expect([second.version, second.publishedAt]).toEqual(["p-old", iso(older)]);
  });

  test("its control: a read of a new publication gives the new publication and its time", () => {
    const db = model({ cover: false });
    covered(db, { version: "p-old", runAt: older });
    const first = read(db).source;
    covered(db, { version: "p-new", runAt: newer });
    const second = read(db).source;
    expect([first.version, first.publishedAt]).toEqual(["p-old", iso(older)]);
    expect([second.version, second.publishedAt]).toEqual(["p-new", iso(newer)]);
  });

  test("a facts read kept from an earlier refresh shows its read time, its publication and the later failure", () => {
    const db = model({ read: false, cover: false });
    covered(db, { version: "p-old", runAt: older });
    const observed = at("2026-12-26T18:00:00Z");
    prepared(db, "g1", observed, {
      reason: "its refresh failed: the store refused the read (ClickHouse 60)",
      failedAt: at("2026-12-26T19:00:00Z"),
    });
    expect(read(db).source).toEqual({
      observedAt: iso(observed),
      version: "p-old",
      publishedAt: iso(older),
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
    expect([source.observedAt, source.version, source.publishedAt]).toEqual([null, null, null]);
    expect(source.reason).toContain("ClickHouse 60");
    expect(delivered.reason).toContain("ClickHouse 60");
    expect(delivered.reason).toContain("26 Dec, 19:00 UTC");
  });

  test("a facts step that never ran leaves the section unknown, with a reason", () => {
    const db = model({ read: false });
    expect(counts(db)).toEqual(unknownCounts);
    expect(read(db).delivered.reason).not.toBeNull();
  });

  test("only the answers over the window give the publication", () => {
    const split = from + 24 * hour;
    const lateFrom = split + hour;
    const pieces = (oldUntil: number) => {
      const db = model({ cover: false });
      covered(db, { until: oldUntil, coveredUntil: oldUntil, version: "p-old", runAt: older });
      covered(db, { since: split, coveredFrom: split, version: "p-new", runAt: newer });
      merge(db, 7, from + hour, [modified(proof, 1, 0)]);
      merge(db, 8, split + 3 * hour, [modified(proof, 1, 0)], { since: split });
      merge(db, 9, split + 4 * hour, [modified(proof, 1, 1)], { since: split });
      return db;
    };
    using db = pieces(split);
    const late = readMerges(db, experiments, lateFrom, to, generation, project);
    expect(late.delivered).toMatchObject({ merges: 2, proofs: 1, reason: null });
    expect(late.source).toMatchObject({ version: "p-new", publishedAt: newerIso, reason: null });

    const whole = read(db);
    expect(whole.delivered).toMatchObject(unknownCounts);
    for (const fact of [experimentId, "p-old", "p-new"])
      expect(whole.delivered.reason).toContain(fact);
    expect(whole.source.reason).toContain(olderIso);
    expect(whole.source.reason).toContain(newerIso);

    using combined = model({ cover: false });
    const other = "spruce-two";
    covered(combined, { version: "p-old", runAt: older });
    covered(combined, { experiment: other, version: "p-new", runAt: newer });
    merge(combined, 7, from + hour, [modified(proof, 1, 0)]);
    merge(combined, 8, split + 3 * hour, [modified(proof, 1, 0)], { experiment: other });
    const two = read(combined, [experimentId, other]);
    expect(two.delivered).toMatchObject({ merges: 2, proofs: 2, reason: null });
    expect(two.source).toMatchObject({ version: "p-new", publishedAt: olderIso });
    expect(two.source.reason).toContain(olderIso);
    expect(two.source.reason).toContain(newerIso);

    using overlapping = pieces(split + 2 * hour);
    const overlap = readMerges(overlapping, experiments, lateFrom, to, generation, project);
    expect(overlap.delivered).toMatchObject(unknownCounts);
  });

  test.each([
    ["2026-12-26T22:00:00.001Z", "2026-12-26T22:00:00.999Z"],
    ["2026-12-26T22:00:00.000Z", "2026-12-26T22:00:59.000Z"],
    ["2026-12-26T22:00:00.000Z", "2026-12-26T23:00:00.000Z"],
  ])("publications %s and %s keep their exact instants in the source's reason", (first, second) => {
    using db = model({ cover: false });
    const other = "spruce-two";
    covered(db, { version: "p-first", runAt: at(first) });
    covered(db, { experiment: other, version: "p-second", runAt: at(second) });
    const { source, delivered } = read(db, [experimentId, other]);
    expect(delivered).toMatchObject({ merges: 0, proofs: 0 });
    expect(source).toMatchObject({ version: "p-second", publishedAt: first });
    expect(source.reason).toContain(first);
    expect(source.reason).toContain(second);
  });

  describe("a scope whose experiments' answers come from two publications", () => {
    const both = ["linux-exp-one", "spruce-two"];
    const scope = (olderOn: string | null) => {
      const db = model({ cover: false });
      for (const id of both)
        covered(db, {
          experiment: id,
          version: id === olderOn ? "p-old" : "p-new",
          runAt: id === olderOn ? older : newer,
        });
      return db;
    };

    for (const olderOn of both)
      for (const order of [both, [...both].reverse()])
        test(`older publication on ${olderOn}, scope ${order.join(" then ")}: the newest publication, the oldest publication's time, and a reason that gives both times`, () => {
          const { source, delivered } = read(scope(olderOn), order);
          expect([source.observedAt, source.version, source.publishedAt]).toEqual([
            iso(to),
            "p-new",
            iso(older),
          ]);
          expect(source.reason).toContain(olderIso);
          expect(source.reason).toContain(newerIso);
          expect(delivered.merges).toBe(0);
        });

    test("its control: one publication for both experiments gives it, its time and no reason", () => {
      expect(read(scope(null), both).source).toEqual({
        observedAt: iso(to),
        version: "p-new",
        publishedAt: iso(newer),
        reason: null,
      });
    });
  });

  describe("a kept read that holds no publication for the window says why its age is unknown", () => {
    const failure = "its refresh failed: the store refused the read (ClickHouse 60)";
    const kept = async (rows: Raw[]) => {
      const db = stepModel();
      await refreshed(db, answering({ [stepExperiment]: rows }).store);
      return db;
    };
    const stepSource = (db: Database, page = "g1") =>
      readMerges(db, [stepExperiment], from, to, page, project).source;
    const unknownAge = (source: MergesRead["source"], name: string) => [
      source.observedAt === null,
      source.version,
      source.publishedAt,
      source.reason?.includes(name) ?? false,
    ];
    const disagreeing = [
      coverage(),
      coverage({ repositoryId: 4002, repo: "acme/helper", version: "v2" }),
    ];

    test("an empty answer, as the step keeps it: the read's time, no publication, and a reason that names the experiment", async () => {
      expect(unknownAge(stepSource(await kept([])), stepExperiment)).toEqual([
        false,
        null,
        null,
        true,
      ]);
    });

    test("an answer whose rows do not agree, as the step keeps it: the read's time, no publication, and a reason that names the experiment", async () => {
      expect(unknownAge(stepSource(await kept(disagreeing)), stepExperiment)).toEqual([
        false,
        null,
        null,
        true,
      ]);
    });

    test("its control: an answer that names its publication, as the step keeps it, gives the publication, its time and no reason", async () => {
      const source = stepSource(await kept([coverage()]));
      const shown = [source.observedAt === null, source.version, source.publishedAt, source.reason];
      expect(shown).toEqual([false, "v1", iso(at("2026-12-27T05:00:00Z")), null]);
    });

    test("an empty answer with a later failure: the reason holds the failure and names the experiment", async () => {
      const db = await kept([]);
      prepared(db, "g1", at("2026-12-27T06:00:00Z"), { reason: failure, failedAt: to + hour });
      const { reason } = stepSource(db, generation);
      expect([reason?.includes(failure), reason?.includes(stepExperiment)]).toEqual([true, true]);
    });

    test("its control: an answer that names its publication, with the same later failure, keeps the failure as the whole reason", async () => {
      const db = await kept([coverage()]);
      prepared(db, "g1", at("2026-12-27T06:00:00Z"), { reason: failure, failedAt: to + hour });
      expect(stepSource(db, generation).reason).toBe(failure);
    });

    test("an experiment with no answer over the window: the reason names it", () => {
      expect(unknownAge(read(model({ cover: false })).source, experimentId)).toEqual([
        false,
        null,
        null,
        true,
      ]);
    });

    test("an experiment with no ID the read takes: the reason names it", () => {
      expect(unknownAge(read(model({ cover: false }), ["pine-two"]).source, "pine-two")).toEqual([
        false,
        null,
        null,
        true,
      ]);
    });

    test("the kept publication has an age even when another experiment has no scoped read", () => {
      const db = model();
      const known = read(db, ["linux-exp-one"]).source;
      const partial = read(db, ["linux-exp-one", "pine-two"]).source;
      expect([known.version, known.publishedAt, known.reason]).toEqual(["v1", iso(to), null]);
      expect([partial.version, partial.publishedAt]).toEqual([known.version, known.publishedAt]);
      expect(partial.reason ?? "").toContain("pine-two");
    });
  });
});
