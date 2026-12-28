import type { Database } from "bun:sqlite";
import { describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { migrations } from "./index";
import { classifyMerge, experimentIdOf, type MergeFile } from "./merges";
import {
  added,
  at,
  type Coverage,
  commit,
  counts,
  covered,
  experimentId,
  experiments,
  fileWithProof,
  from,
  hour,
  launched,
  member,
  merge,
  model,
  modified,
  prepared,
  proof,
  read,
  repo,
  runKey,
  to,
  unknownCounts,
  word,
} from "./merges.fixture";
import ruleCases from "./proof-rule-v5-cases.json";

describe("the kind of each merge, by the published rule", () => {
  for (const { name, rule, files: list, kind, evidence } of ruleCases)
    test(`${name} (${rule})`, () => {
      const files = list as readonly MergeFile[];
      expect<string>(classifyMerge(evidence, files).kind).toBe(kind);
      const db = model();
      merge(db, 1, "2026-12-25T10:00:00Z", files, { evidence });
      expect<string[]>(read(db).delivered.pulls.map((pull) => pull.kind)).toEqual([kind]);
    });

  test.each(["complete", "incomplete", "no_proof_path", "future_format", "disagree"])(
    "an unrecognized evidence value (%s) makes the merge unknown",
    (evidence) => {
      expect(classifyMerge(evidence, [modified(proof, 1, 0)])).toEqual({
        kind: "unknown",
        gap: "evidence",
      });
    }
  );

  test("a merge and direct push name their uncounted files even without declarations", () => {
    const db = model();
    const mergeReason = "unsupported_lean_header";
    const pushReason = "rocq_not_read";
    merge(
      db,
      1,
      "2026-12-25T10:00:00Z",
      [
        { ...added("kernel/mm/Unreadable.lean", null), complete: 0, reason: mergeReason },
        { ...added("kernel/mm/Model.lean", 0), declarations: [] },
      ],
      { evidence: "declarations_incomplete" }
    );
    commit(
      db,
      "d1",
      "direct",
      "2026-12-25T12:00:00Z",
      [{ ...added("kernel/mm/Unreadable.v", null), complete: 0, reason: pushReason }],
      "declarations_incomplete"
    );
    const { pulls, commits } = read(db).delivered;
    expect({
      pulls: pulls.map(({ kind, changedPaths }) => [kind, changedPaths]),
      commits: commits.map(({ kind, changedPaths }) => [kind, changedPaths]),
    }).toEqual({
      pulls: [["unknown", [{ path: "kernel/mm/Unreadable.lean", reason: mergeReason }]]],
      commits: [["unknown", [{ path: "kernel/mm/Unreadable.v", reason: pushReason }]]],
    });
  });

  test("an unread v5 file without a collector reason has an explanation", () => {
    const db = model();
    const path = "Wren/Read/Unreadable.lean";
    merge(db, 1, "2026-12-25T10:00:00Z", [{ ...added(path, null), complete: 0 }], {
      evidence: "declarations_incomplete",
    });
    expect(read(db).delivered.pulls[0]?.changedPaths).toEqual([
      { path, reason: expect.stringMatching(/\S+ \S+/) },
    ]);
  });

  test("a complete file has no reason even when another file makes the merge unknown", () => {
    const db = model();
    merge(
      db,
      1,
      "2026-12-25T10:00:00Z",
      [modified(proof, 1, 0), { ...added("Wren/Read/Unreadable.lean", null), complete: 0 }],
      { evidence: "declarations_incomplete" }
    );
    const [pull] = read(db).delivered.pulls;
    expect(pull?.kind).toBe("unknown");
    expect(pull?.changedPaths).toContainEqual({ path: proof, reason: null });
  });

  test("a delivered proof counts once when several declarations lose placeholders", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [
      modified("kernel/sched/Rules.lean", 1, 0),
      modified("kernel/mm/Rules.lean", 2, 0),
      modified("kernel/fs/Rules.lean", 0, 1),
    ]);
    expect({ ...counts(db), reason: read(db).delivered.reason }).toEqual({
      merges: 1,
      proofs: 1,
      proofChanges: 0,
      unknown: 0,
      reason: null,
    });
  });

  test("a merge lists only paths with proof declarations and uses the old path of a removed file", () => {
    const db = model();
    merge(
      db,
      7,
      "2026-12-25T10:00:00Z",
      [
        fileWithProof("renamed", "kernel/old/Proof.lean", "kernel/sched/Proof.lean", 1, 0),
        fileWithProof("deleted", "kernel/gone/Proof.lean", null, 0, null),
        { ...modified("kernel/data/Proof.lean", 0, 0), declarations: [] },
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
          { path: "kernel/gone/Proof.lean", reason: null },
          { path: "kernel/sched/Proof.lean", reason: null },
        ],
      },
    ]);
  });

  test("merges whose evidence is not complete leave the counts unknown, and the merge count known", () => {
    const db = model();
    merge(db, 1, "2026-12-25T10:00:00Z", [modified("kernel/sched/Proof.lean", 1, 0)]);
    merge(db, 2, "2026-12-25T11:00:00Z", [], { evidence: "declarations_incomplete" });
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
    merge(db, 4, "2026-12-26T10:00:00Z", [], { evidence: "declarations_incomplete" });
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

  test("one merge revision that two experiments name with two pull request numbers is a merge of unknown kind", () => {
    const db = model();
    covered(db, { experiment: "linux-exp-two" });
    merge(db, 7, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], { sha: "m1" });
    merge(db, 8, "2026-12-25T10:00:00Z", [modified(proof, 1, 0)], {
      sha: "m1",
      experiment: "linux-exp-two",
    });
    expect(counts(db, ["linux-exp-one", "linux-exp-two"])).toEqual({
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
    expect(read(db).delivered.reason).toContain("two different merge times");
  });
});

describe("the reasons a merge's kind is unknown", () => {
  const addByGap: Record<string, (db: Database, n: number) => void> = {
    attribution: (db, n) =>
      merge(db, null, from + n * 60_000, [modified(proof, 1, 0)], {
        sha: `a${n}`,
        attribution: "unattributed",
      }),
    count: (db, n) => merge(db, n, from + n * 60_000, [modified(proof, 1, null)]),
    declarations: (db, n) =>
      merge(db, n, from + n * 60_000, [{ ...modified(proof, 1, 0), declarations: undefined }]),
    files: (db, n) => merge(db, n, from + n * 60_000, [], { evidence: "declarations_incomplete" }),
    fit: (db, n) =>
      merge(db, n, from + n * 60_000, [
        fileWithProof("added", "DemoPreviousState.lean", "x/Proof.lean", null, 0),
      ]),
  };

  test("each gap gives a distinct reason for an unknown merge", () => {
    const reasons = Object.values(addByGap).map((add) => {
      const db = model();
      add(db, 1);
      const { reason, unknown, proofs } = read(db).delivered;
      expect([unknown, proofs]).toEqual([1, null]);
      expect(reason?.trim()).toBeTruthy();
      return reason;
    });
    expect(new Set(reasons).size).toBe(reasons.length);
  });

  test("the reason counts the merges of each gap", () => {
    const db = model();
    let n = 0;
    for (const [index, add] of Object.values(addByGap).entries())
      for (let copy = 0; copy <= index; copy += 1) add(db, ++n);
    const { delivered } = read(db);
    expect(delivered.unknown).toBe(15);
    for (const count of [1, 2, 3, 4, 5]) expect(delivered.reason).toMatch(word(count));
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

  test("a window outside the period the read asked for is unknown, with a reason that names the experiment and the window", () => {
    const db = model({ cover: false });
    covered(db, { since: from + hour });
    expect(counts(db)).toEqual(unknownCounts);
    const reason = read(db).delivered.reason ?? "";
    expect([reason.includes(experimentId), reason.includes("window")]).toEqual([true, true]);
  });

  test("a window that ends after the period the read asked for is unknown, with a reason that names the experiment and the window", () => {
    const db = model({ cover: false });
    covered(db, { until: to - hour });
    expect(counts(db)).toEqual(unknownCounts);
    const reason = read(db).delivered.reason ?? "";
    expect([reason.includes(experimentId), reason.includes("window")]).toEqual([true, true]);
  });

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
    const reason = read(db).delivered.reason ?? "";
    expect([reason.includes(experimentId), reason.includes("publication")]).toEqual([true, true]);
  });

  test("pieces that name two run keys are unknown, with a reason that says so", () => {
    const db = pieces({ key: "one-launch-2" });
    expect(counts(db)).toEqual(unknownCounts);
    const reason = read(db).delivered.reason ?? "";
    expect([reason.includes(experimentId), reason.includes("run key")]).toEqual([true, true]);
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
        changedPaths: [{ path: "kernel/mm/Proof.lean", reason: null }],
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
    commit(db, "d2", "direct", "2026-12-25T12:00:00Z", [
      { ...modified("kernel/mm/Proof.lean", 1, 0), declarations: [] },
    ]);

    expect(read(db).delivered.commits).toEqual([]);
  });

  test("a direct push that may touch a proof is listed with an unknown kind", () => {
    const db = model();
    commit(db, "d4", "direct", "2026-12-25T12:00:00Z", [], "declarations_incomplete");
    expect(read(db).delivered.commits).toEqual([
      {
        repo,
        repositoryId: 4001,
        runKey,
        sha: "d4",
        committedAt: "2026-12-25T12:00:00.000Z",
        kind: "unknown",
        changedPaths: null,
      },
    ]);
    expect(read(db).delivered.proofs).toBe(0);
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
    commit(db, "u2", "none", "2026-12-25T12:00:00Z", [
      { ...modified("kernel/mm/Proof.lean", 1, 0), declarations: [] },
    ]);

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
    commit(db, "n2", "none", "2026-12-25T12:00:00Z", [], "declarations_incomplete");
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
