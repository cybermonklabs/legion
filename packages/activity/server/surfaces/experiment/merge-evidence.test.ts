import { expect, test } from "bun:test";
import { apiRoutes } from "../../../shared/routes";
import { routeRunner } from "../../http";
import { type Model, surfaceStepBudgetMs } from "../../model";
import { migrate } from "../../model/schema";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import type { SurfaceDependencies } from "../../surface-modules";
import { type Experiment, experimentSchema } from "./contract";
import { migrations, routes } from "./index";
import { mergeFactsRefresh } from "./merge-facts";
import { answering, commitRow, coverage, mergeRow, type Raw } from "./merge-facts.fixture";
import { readMerges } from "./merges";
import { day, experimentModel, fixtureProject } from "./read.fixture";
import { withSettings } from "./settings.fixture";

const readPath = "Sample/Read.lean";
const survivorPath = "Sample/Surviving.lean";
const repo = "example/current";
const earlierName = "example/Alpha";
const laterName = "example/Zed";
const revisionTime = "2026-12-26 01:00:00.000";
const experiment = "forest-exp-a";
const secondExperiment = "linux-exp-b";
const window = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };

function proof(before: number, path = readPath, name = "Sample.read") {
  return {
    old_path: path,
    new_path: path,
    status: "modified",
    before_count: before,
    after_count: 0,
    complete: 1,
    declarations: [
      { side: "before", kind: "theorem", name, count: before },
      { side: "after", kind: "theorem", name, count: 0 },
    ],
  };
}

function withDefinition(theoremCount: number) {
  const file = proof(theoremCount);
  return {
    ...file,
    before_count: 2,
    declarations: [
      ...file.declarations.slice(0, 1),
      { side: "before", kind: "def", name: "Sample.helper", count: 2 - theoremCount },
      ...file.declarations.slice(1),
      { side: "after", kind: "def", name: "Sample.helper", count: 0 },
    ],
  };
}

const proofFile = proof(1);
const complete = (file: Raw = proofFile): Observation => ({ files: [file] });
const refused = (reason: string): Observation => ({
  evidence: "declarations_incomplete",
  files: [
    { ...proofFile, before_count: null, after_count: null, complete: 0, declarations: [], reason },
  ],
});
const definitions = {
  ...proof(1, "Sample/Definitions.lean"),
  declarations: [
    { side: "before", kind: "def", name: "Sample.definition", count: 1 },
    { side: "after", kind: "def", name: "Sample.definition", count: 0 },
  ],
};
const comparisonUnavailable = { evidence: "declarations_incomplete", files: [] };

interface Observation {
  files: Raw[];
  evidence?: string;
  measure?: string | null;
  coverageMeasure?: string | null;
  repo?: string;
  registrationVersion?: string;
  uncovered?: boolean;
  coveredUntil?: string;
  mergedAt?: string;
}

type ChangedPaths = Experiment["delivered"]["pulls"][number]["changedPaths"];
type Expected = {
  changedPaths: ChangedPaths;
  repo?: string;
  reason: boolean;
  sourceReason?: boolean;
  noPublication?: boolean;
  repositories?: string[];
  withheldFor?: "saved" | "declarations" | "comparison_unavailable";
} & (
  | { kind: null; counts: [null, null, null, null] }
  | { kind: "proof" | "unknown" | "other"; counts: [number, number | null, number | null, number] }
);

const proved: Expected = {
  counts: [1, 1, 0, 0],
  kind: "proof",
  changedPaths: [{ path: readPath, reason: null }],
  reason: false,
};
const unknown: Expected = {
  counts: [1, null, null, 1],
  kind: "unknown",
  changedPaths: null,
  reason: true,
};
const withheld = { ...unknown, withheldFor: "saved" } satisfies Expected;
const noDeclarations = { ...unknown, withheldFor: "declarations" } satisfies Expected;
const unavailable = { ...unknown, withheldFor: "comparison_unavailable" } satisfies Expected;
const survivor = { ...unknown, changedPaths: [{ path: survivorPath, reason: null }] };
const unknownWindow: Expected = {
  counts: [null, null, null, null],
  kind: null,
  changedPaths: null,
  reason: true,
  sourceReason: true,
};
const rejected: Expected = { ...unknownWindow, noPublication: true, repositories: [] };

const dispatchCases: [name: string, observations: Observation[], expected: Expected][] = [
  ["one proof with one placeholder", [complete()], proved],
  ["one proof with two placeholders", [complete(proof(2))], proved],
  ["two agreeing measures", [complete(), complete()], proved],
  ["three agreeing measures", [complete(), complete(), complete()], proved],
  ["different status", [complete(), complete({ ...proofFile, status: "changed" })], unknown],
  ["different paths", [complete(), complete(proof(1, "Sample/Write.lean"))], unknown],
  [
    "different declaration counts at the same file total",
    [complete(withDefinition(1)), complete(withDefinition(2))],
    unknown,
  ],
  ["different counts with the same proof verdict", [complete(), complete(proof(2))], unknown],
  ["different verdicts", [complete(), complete(proof(0))], unknown],
  [
    "different reasons on complete reads",
    [complete({ ...proofFile, reason: "stale_a" }), complete({ ...proofFile, reason: "stale_b" })],
    proved,
  ],
  [
    "different refusal reasons",
    [refused("rocq_not_read"), refused("source_not_read")],
    { ...unknown, changedPaths: [{ path: readPath, reason: "rocq_not_read" }] },
  ],
  [
    "no supplied refusal reason",
    [refused(""), refused("")],
    {
      ...unknown,
      changedPaths: [{ path: readPath, reason: "the merge facts give no reason for this file" }],
    },
  ],
  ["complete and refused", [complete(), refused("rocq_not_read")], unknown],
  [
    "definitions only",
    [complete(definitions), complete(definitions)],
    { counts: [1, 0, 0, 0], kind: "other", changedPaths: null, reason: false },
  ],
  ["comparison unavailable", [comparisonUnavailable, comparisonUnavailable], unavailable],
  [
    "an unavailable comparison beside a complete read",
    [comparisonUnavailable, { ...complete(), registrationVersion: "4" }],
    unavailable,
  ],
  ["one measure lacks coverage", [complete(), { ...complete(), uncovered: true }], unknownWindow],
  [
    "agreement under two repository names",
    [
      { ...complete(), repo: laterName },
      { ...complete(), repo: earlierName },
    ],
    { ...proved, repo: "example/Alpha" },
  ],
  [
    "a different repository name survives conflict",
    [
      { ...complete(), repo: laterName },
      { ...complete(proof(2)), repo: laterName },
      { ...complete(proof(1, survivorPath)), repo: earlierName },
    ],
    { ...survivor, repo: "example/Alpha" },
  ],
  [
    "a different registration survives conflict",
    [
      complete(),
      complete(proof(2)),
      { ...complete(proof(1, survivorPath)), registrationVersion: "4" },
    ],
    survivor,
  ],
  [
    "different declaration order",
    [complete(), complete({ ...proofFile, declarations: proofFile.declarations.toReversed() })],
    unknown,
  ],
  [
    "different file order",
    [
      { files: [proofFile, proof(1, "Sample/Write.lean", "Sample.write")] },
      { files: [proof(1, "Sample/Write.lean", "Sample.write"), proofFile] },
    ],
    {
      ...proved,
      changedPaths: [
        { path: "Sample/Read.lean", reason: null },
        { path: "Sample/Write.lean", reason: null },
      ],
    },
  ],
  [
    "one measure has short coverage",
    [complete(), { ...complete(), coveredUntil: "2026-12-26 12:00:00.000" }],
    unknownWindow,
  ],
  [
    "different merge times",
    [complete(), { ...complete(), mergedAt: "2026-12-26 02:00:00.000" }],
    unknownWindow,
  ],
];

function rowsOf(observations: Observation[], experimentId = experiment) {
  return observations.flatMap((observation, index) => {
    const source = {
      measure:
        observation.measure === undefined
          ? ["proofs", "reviews", "changes"][index]
          : observation.measure,
      experimentId,
      runAt: "2026-12-27 00:02:00.000",
      repo: observation.repo ?? repo,
      registrationVersion: observation.registrationVersion ?? "3",
    };
    const evidence = {
      ...source,
      evidence: observation.evidence ?? "declarations_complete",
      files: observation.files,
    };
    return [
      ...(observation.uncovered
        ? []
        : [
            coverage({
              ...source,
              ...(observation.coverageMeasure === undefined
                ? {}
                : { measure: observation.coverageMeasure }),
              ...(observation.coveredUntil === undefined
                ? {}
                : { coveredUntil: observation.coveredUntil }),
            }),
          ]),
      mergeRow("merge-a", 31, observation.mergedAt ?? revisionTime, evidence),
      { ...commitRow("push-a", "direct", revisionTime), ...evidence },
    ];
  });
}

async function refresh(model: Model, answers: Record<string, Raw[]>) {
  const { store, reads } = answering(answers);
  const cut = { ...day, previous: null, observedAt: day.to + 300_000 };
  const prepared = await prepareSurfaces(
    model.db,
    surfaceGenerationRead(model.db, "experiment_memberships"),
    [mergeFactsRefresh(store, fixtureProject)],
    cut,
    new AbortController().signal,
    surfaceStepBudgetMs
  );
  writeSurfaces(model.db, prepared, "g", cut.observedAt, surfaceStepBudgetMs);
  expect(reads.map(({ params }) => params.experiment_id).sort()).toEqual(
    Object.keys(answers).sort()
  );
}

function clearComparisons(model: Model, experimentId: string | null = null) {
  model.db.run(
    "UPDATE experiment_merge_facts SET comparison = NULL WHERE ?1 IS NULL OR experiment_id = ?1",
    [experimentId]
  );
  model.db.run(
    `UPDATE experiment_merge_facts SET declaration_kind = NULL, declaration_gap = NULL
     WHERE declaration_gap = 'declarations' AND (?1 IS NULL OR experiment_id = ?1)`,
    [experimentId]
  );
}

async function checkItem(
  observations: Observation[],
  expected: Expected,
  mode: "listed" | "reversed" | "saved" | "legacy"
) {
  using model = experimentModel();
  const rows = rowsOf(observations);
  await refresh(model, { [experiment]: mode === "reversed" ? rows.toReversed() : rows });
  if (mode === "saved" || mode === "legacy") {
    if (
      model.db
        .query(
          "SELECT 1 FROM pragma_table_info('experiment_merge_facts') WHERE name = 'comparison'"
        )
        .get()
    )
      clearComparisons(model);
    if (mode === "legacy") {
      model.db.run("UPDATE experiment_merge_facts SET segment = json_remove(segment, '$[3]')");
      model.db.run("UPDATE experiment_merge_files SET segment = json_remove(segment, '$[3]')");
      model.db.run("UPDATE experiment_merge_coverage SET segment = json_remove(segment, '$[3]')");
    }
  }
  await expectItem(model, expected);
}

async function readItem(model: Model, ids: string[]) {
  const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
    routeRunner(routes({ model } as unknown as SurfaceDependencies))
  );
  const query = new URLSearchParams(window);
  for (const id of ids) query.append("experiment", id);
  const response = await runner.run(
    new Request(`http://activity.test${apiRoutes.experiment}?${query}`),
    "tester",
    new AbortController().signal
  );
  expect(response.status).toBe(200);
  const item = experimentSchema.parse(JSON.parse(response.body));
  const { receipt } = item;
  expect(receipt.window).toEqual(window);
  const selected = receipt.scope.kind === "experiments" ? receipt.scope.ids.toSorted() : null;
  expect(selected).toEqual(ids.toSorted());
  return item;
}

async function expectItem(model: Model, expected: Expected, ids = [experiment]) {
  const { delivered, sources } = await readItem(model, ids);
  const source = sources.merges;
  const {
    merges,
    proofs,
    proofChanges,
    unknown: unknownMerges,
    reason,
    days,
    pulls,
    commits,
  } = delivered;
  const common = {
    repo: expected.repo ?? "example/current",
    repositoryId: 4001,
    runKey: "one-launch-1",
    ...(expected.changedPaths === null
      ? ({
          changedPaths: null,
          changedPathsReason:
            expected.withheldFor ?? (expected.kind === "other" ? "no_proof_paths" : "fit"),
        } as const)
      : { changedPaths: expected.changedPaths }),
  };
  expect({
    counts: [merges, proofs, proofChanges, unknownMerges],
    reason: reason !== null,
    source: {
      reason: source.reason !== null,
      version: source.version,
      publishedAt: source.publishedAt,
    },
    days,
    pulls,
    commits,
  }).toEqual({
    counts: expected.counts,
    reason: expected.reason,
    source: {
      reason: expected.sourceReason ?? false,
      version: expected.noPublication ? null : "v1",
      publishedAt: expected.noPublication ? null : "2026-12-27T00:02:00.000Z",
    },
    days:
      expected.kind === null
        ? []
        : [
            {
              day: window.from,
              merges: expected.counts[0],
              proofs: expected.counts[1],
              proofChanges: expected.counts[2],
            },
          ],
    pulls:
      expected.kind === null
        ? []
        : [
            {
              ...common,
              kind: expected.kind,
              number: 31,
              sha: "merge-a",
              mergedAt: "2026-12-26T01:00:00.000Z",
            },
          ],
    commits:
      expected.kind === null || expected.kind === "other"
        ? []
        : [
            {
              ...common,
              kind: expected.kind,
              sha: "push-a",
              committedAt: "2026-12-26T01:00:00.000Z",
            },
          ],
  });
  if (expected.withheldFor) {
    const read = readMerges(
      model.db,
      ids,
      Date.parse(window.from),
      Date.parse(window.to),
      "g",
      fixtureProject
    );
    expect(Object.entries(read.gaps).filter(([, count]) => count > 0)).toEqual([
      [expected.withheldFor, 1],
    ]);
    expect(reason).toBe(read.delivered.reason);
  }
  if (expected.sourceReason && !expected.noPublication)
    expect(source.reason).toBe(delivered.reason);
  if (expected.repositories !== undefined)
    expect(delivered.repositories.map(({ repo }) => repo)).toEqual(expected.repositories);
  return delivered;
}

for (const [name, observations, expected] of dispatchCases) {
  for (const order of ["listed", "reversed"] as const)
    test(`${name}, ${order} provider rows`, () => checkItem(observations, expected, order));
}

const beforeComparison: typeof dispatchCases = [
  ["single measure", [complete()], withheld],
  ["two agreeing measures", [complete(), complete()], withheld],
  ["two different counts", [complete(), complete(proof(2))], withheld],
  [
    "equal file counts with different declarations",
    [complete(withDefinition(1)), complete(withDefinition(2))],
    withheld,
  ],
  [
    "one named and one unnamed measure",
    [{ ...complete(withDefinition(1)), measure: null }, complete(withDefinition(2))],
    withheld,
  ],
  [
    "two names for one repository",
    [
      { ...complete(), repo: laterName },
      { ...complete(), repo: earlierName },
    ],
    { ...withheld, repo: "example/Alpha" },
  ],
];
for (const [name, observations, expected] of beforeComparison)
  test(`saved without the file comparison, ${name}`, () =>
    checkItem(observations, expected, "saved"));

const legacyRead = "Sample/Read/Proof.lean";
const legacyWrite = "Sample/Write/Proof.lean";
function filenames(path = legacyRead): Observation {
  return {
    evidence: "complete",
    files: [
      {
        old_path: path,
        new_path: path,
        status: "modified",
        before_count: 1,
        after_count: 0,
        complete: 1,
      },
    ],
  };
}

test("saved filename-only evidence withheld with earlier segment keys", () =>
  checkItem(
    [filenames(), { ...filenames(legacyWrite), registrationVersion: "4" }],
    withheld,
    "legacy"
  ));

test.each(["listed", "reversed"] as const)(
  "fresh filename-only evidence withholds counts and paths, %s rows",
  (order) => checkItem([filenames()], noDeclarations, order)
);

const taggedFilenames = {
  ...filenames(readPath),
  evidence: "declarations_complete",
};

for (const order of ["listed", "reversed"] as const) {
  test(`a declaration tag without declarations withholds the revision, ${order}`, () =>
    checkItem([taggedFilenames], noDeclarations, order));

  test(`a tag without declarations cannot clear an unread file reason, ${order}`, () =>
    checkItem(
      [refused("file read failed"), { ...taggedFilenames, registrationVersion: "4" }],
      noDeclarations,
      order
    ));

  test(`a genuine unread file preserves its reason, ${order}`, () =>
    checkItem(
      [refused("file read failed")],
      { ...unknown, changedPaths: [{ path: readPath, reason: "file read failed" }] },
      order
    ));

  test(`a complete empty declaration list clears the file reason, ${order}`, () =>
    checkItem(
      [
        refused("file read failed"),
        { ...complete({ ...proof(0), declarations: [] }), registrationVersion: "4" },
        { ...complete(proof(1, survivorPath)), registrationVersion: "5" },
      ],
      {
        ...unknown,
        changedPaths: [
          { path: readPath, reason: null },
          { path: survivorPath, reason: null },
        ],
      },
      order
    ));
}

test("a saved comparison with only counts on a completed file requires a fresh read", async () => {
  using model = experimentModel();
  await refresh(model, {
    [experiment]: rowsOf([
      refused("file read failed"),
      { ...complete(), registrationVersion: "4" },
    ]),
  });
  const oldComparison = JSON.stringify([
    "declarations_complete",
    [JSON.stringify([readPath, readPath, "modified", 1, 0, 1, null])],
  ]);
  model.db.run(
    `UPDATE experiment_merge_facts SET comparison = ?, declaration_kind = 'unknown',
       declaration_gap = 'count' WHERE json_extract(segment, '$[2]') = '4'`,
    [oldComparison]
  );
  await expectItem(model, withheld);
});

for (const [name, declared, expected] of [
  [
    "definitions",
    complete({ ...definitions, old_path: legacyRead, new_path: legacyRead }),
    { counts: [1, 0, 0, 0], kind: "other", changedPaths: null, reason: false },
  ],
  [
    "a theorem",
    complete(proof(1, legacyRead)),
    { ...proved, changedPaths: [{ path: legacyRead, reason: null }] },
  ],
] satisfies [string, Observation, Expected][]) {
  test(`a scoped refresh counts proof work from ${name} after an unverified save`, async () => {
    using model = experimentModel();
    await refresh(model, { [experiment]: rowsOf([filenames()]) });
    clearComparisons(model);
    await expectItem(model, withheld);
    await refresh(model, { [experiment]: rowsOf([declared]) });
    await expectItem(model, expected);
  });
}

test.each([false, true])(
  "selected filename-only evidence with a verified observation, reversed: %s",
  async (reverse) => {
    using model = experimentModel();
    launchSecondExperiment(model);
    const selection = reverse ? [secondExperiment, experiment] : [experiment, secondExperiment];
    const verified = rowsOf([complete()], secondExperiment);
    await refresh(model, { [experiment]: rowsOf([filenames()]), [secondExperiment]: verified });
    clearComparisons(model, experiment);
    await expectItem(model, withheld, selection);
    await expectItem(model, proved, [secondExperiment]);
    await refresh(model, { [experiment]: rowsOf([complete()]), [secondExperiment]: verified });
    await expectItem(model, proved, selection);
  }
);

for (const [name, duplicate, wanted, savedWithoutComparison] of [
  ["filenames", filenames(), noDeclarations, false],
  ["a declaration tag without declarations", taggedFilenames, noDeclarations, false],
  ["an unavailable comparison", comparisonUnavailable, unavailable, false],
  ["a claimed complete read without files", { files: [] }, unavailable, false],
  [
    "a complete report of no proof-language files",
    { evidence: "no_lean_or_rocq_file", files: [] },
    survivor,
    false,
  ],
  ["different declaration counts", complete(proof(2)), survivor, true],
] satisfies [string, Observation, Expected, boolean][]) {
  test.each([false, true])(
    `a same-segment conflict with ${name} and an independently read path, reversed: %s`,
    async (reverse) => {
      using model = experimentModel();
      const rows = rowsOf([
        complete(),
        { ...duplicate, measure: "proofs", uncovered: true },
        { ...complete(proof(1, survivorPath)), repo: "example/renamed" },
      ]);
      await refresh(model, { [experiment]: reverse ? rows.toReversed() : rows });
      await expectItem(model, wanted);
      if (savedWithoutComparison) {
        model.db.run(
          "UPDATE experiment_merge_facts SET comparison = NULL WHERE evidence = 'disagree'"
        );
        await expectItem(model, withheld);
      }
    }
  );
}

const pooledCases: [
  name: string,
  first: Observation,
  second: Observation,
  before: Expected,
  after: Expected,
  singleton: [Expected, Expected],
][] = [
  [
    "different declaration counts",
    complete(withDefinition(1)),
    complete(withDefinition(2)),
    withheld,
    unknown,
    [proved, proved],
  ],
  ["agreeing declarations", complete(), complete(), withheld, proved, [proved, proved]],
  [
    "different repository names and registrations",
    { ...complete(), repo: laterName },
    { ...complete(proof(1, survivorPath)), repo: earlierName, registrationVersion: "4" },
    { ...withheld, repo: earlierName, repositories: [earlierName, laterName] },
    {
      ...proved,
      repo: earlierName,
      repositories: [earlierName, laterName],
      changedPaths: [
        { path: readPath, reason: null },
        { path: survivorPath, reason: null },
      ],
    },
    [
      { ...proved, repo: laterName },
      { ...proved, repo: earlierName, changedPaths: [{ path: survivorPath, reason: null }] },
    ],
  ],
  [
    "legacy filenames",
    filenames(),
    filenames(legacyWrite),
    withheld,
    noDeclarations,
    [noDeclarations, noDeclarations],
  ],
];

function launchSecondExperiment(model: Model) {
  model.db.run("UPDATE experiment_memberships SET evidence = ? WHERE experiment_id = ?", [
    '["experiment_path"]',
    secondExperiment,
  ]);
}

for (const [name, first, second, before, after, singleton] of pooledCases) {
  for (const reverse of [false, true]) {
    test(`${name} across saved experiments, ${reverse ? "reversed" : "listed"} selection`, async () => {
      using model = experimentModel();
      launchSecondExperiment(model);
      const selection = reverse ? [secondExperiment, experiment] : [experiment, secondExperiment];
      const single = [reverse ? secondExperiment : experiment];
      const expectedSingle = singleton[reverse ? 1 : 0];
      const answers = {
        [experiment]: rowsOf([first]),
        [secondExperiment]: rowsOf([second], secondExperiment),
      };
      await refresh(model, answers);
      clearComparisons(model);
      await expectItem(model, { ...withheld, repo: expectedSingle.repo }, single);
      await expectItem(model, before, selection);
      await refresh(model, answers);
      await expectItem(model, expectedSingle, single);
      await expectItem(model, after, selection);
    });
  }
}

test.each(["push only", "attributed merge", "unattributed merge"] as const)(
  "a saved conflict without a comparison needs a fresh read: %s",
  async (selection) => {
    using model = experimentModel();
    const pushOnly = selection === "push only";
    const number = selection === "unattributed merge" ? null : 31;
    const rows = rowsOf([complete(), { ...complete(proof(2)), measure: "proofs", uncovered: true }])
      .filter(({ kind }) => !pushOnly || kind !== "merge")
      .map((row) => (row.kind === "merge" ? { ...row, pr: number } : row));
    await refresh(model, { [experiment]: rows });
    clearComparisons(model);
    const { delivered, sources } = await readItem(model, [experiment]);
    expect([delivered.merges, delivered.proofs, delivered.proofChanges, delivered.unknown]).toEqual(
      pushOnly ? [0, 0, 0, 0] : [1, null, null, 1]
    );
    expect(delivered.pulls).toMatchObject(
      pushOnly ? [] : [{ number, kind: "unknown", changedPaths: null, changedPathsReason: "saved" }]
    );
    expect(delivered.commits).toMatchObject([
      { sha: "push-a", kind: "unknown", changedPaths: null, changedPathsReason: "saved" },
    ]);
    expect(sources.merges.reason).toBeNull();
    if (pushOnly) expect(delivered.reason).toBeNull();
  }
);

test.each(["saved declarations", "fresh filenames"] as const)(
  "a push with %s explains withheld paths without affecting merge totals",
  async (input) => {
    using model = experimentModel();
    launchSecondExperiment(model);
    const answers = {
      [experiment]: rowsOf([complete()]).filter(({ kind }) => kind !== "merge"),
      [secondExperiment]: rowsOf([complete()], secondExperiment).filter(
        ({ kind }) => kind !== "merge"
      ),
    };
    const selection = [experiment, secondExperiment];
    if (input === "fresh filenames") {
      await refresh(model, {
        [experiment]: rowsOf([filenames()]).filter(({ kind }) => kind !== "merge"),
        [secondExperiment]: rowsOf([filenames()], secondExperiment).filter(
          ({ kind }) => kind !== "merge"
        ),
      });
    } else {
      await refresh(model, answers);
      model.db.run("UPDATE experiment_merge_facts SET comparison = NULL");
    }
    const before = await readItem(model, selection);
    const pushReason = before.delivered.commits[0]?.changedPathsReason;
    expect(before.delivered).toMatchObject({
      merges: 0,
      proofs: 0,
      proofChanges: 0,
      unknown: 0,
      reason: null,
      pulls: [],
      commits: [
        {
          sha: "push-a",
          committedAt: "2026-12-26T01:00:00.000Z",
          kind: "unknown",
          changedPaths: null,
          changedPathsReason: input === "fresh filenames" ? "declarations" : "saved",
        },
      ],
    });
    expect(pushReason?.trim()).toBeTruthy();
    const state =
      input === "fresh filenames"
        ? { evidence: "complete", gap: "declarations", comparison: null }
        : { evidence: "declarations_complete", gap: null, comparison: null };
    expect(
      model.db
        .query(
          `SELECT evidence, declaration_gap AS gap, comparison FROM experiment_merge_facts
           WHERE kind = 'commit' AND sha = 'push-a'`
        )
        .all()
    ).toEqual([state, state]);
    expect(before.sources.merges.reason).toBeNull();
    await refresh(model, answers);
    const after = await readItem(model, selection);
    expect(after.delivered.commits).toEqual([
      {
        repo: "example/current",
        repositoryId: 4001,
        runKey: "one-launch-1",
        sha: "push-a",
        committedAt: "2026-12-26T01:00:00.000Z",
        kind: "proof",
        changedPaths: [{ path: readPath, reason: null }],
      },
    ]);
  }
);

const unnamedCases: typeof dispatchCases = [
  [
    "two spellings of unnamed coverage",
    [
      { ...complete(), measure: null },
      { ...complete(), measure: "" },
    ],
    rejected,
  ],
  ["named and unnamed coverage", [complete(), { ...complete(), measure: null }], proved],
  ["only null coverage", [{ ...complete(), measure: null }], proved],
  ["only empty coverage", [{ ...complete(), measure: "" }], proved],
  [
    "null coverage for empty revision measure",
    [{ ...complete(), measure: "", coverageMeasure: null }],
    proved,
  ],
  [
    "empty coverage for null revision measure",
    [{ ...complete(), measure: null, coverageMeasure: "" }],
    proved,
  ],
];

for (const [name, observations, expected] of unnamedCases) {
  for (const order of ["listed", "reversed"] as const)
    test(`${name}, ${order} provider rows`, () => checkItem(observations, expected, order));
}

test("upgrading an old unnamed duplicate invalidates only its saved answer", async () => {
  using model = experimentModel();
  launchSecondExperiment(model);
  await refresh(model, {
    [experiment]: rowsOf([complete(), { ...complete(), measure: "" }]),
    [secondExperiment]: rowsOf([{ ...complete(), measure: null }], secondExperiment),
  });

  for (const table of [
    "experiment_merge_coverage",
    "experiment_merge_facts",
    "experiment_merge_files",
  ])
    model.db.run(
      `UPDATE ${table} SET segment = json_set(segment, '$[3]', NULL)
      WHERE (experiment_id = ? AND json_extract(segment, '$[3]') = 'proofs')
        OR experiment_id = ?`,
      [experiment, secondExperiment]
    );
  model.db.run(
    `UPDATE experiment_merge_coverage SET measure = NULL
    WHERE experiment_id = ? AND measure = 'proofs'`,
    [experiment]
  );
  await expectItem(model, proved);
  model.db.run("DELETE FROM schema_migrations WHERE id = 'experiment.018'");
  migrate(model.db, migrations);

  await expectItem(model, proved, [secondExperiment]);
  await expectItem(model, rejected);
});

for (const reverse of [false, true]) {
  test(`two covered merge commits of one pull, ${reverse ? "reversed" : "listed"} rows`, async () => {
    using model = experimentModel();
    const rows = rowsOf([complete()]);
    rows.push(
      mergeRow("merge-b", 31, "2026-12-26 02:00:00.000", {
        experimentId: experiment,
        runAt: "2026-12-27 00:02:00.000",
        repo,
        registrationVersion: "3",
        evidence: "declarations_complete",
        files: [proofFile],
      })
    );
    await refresh(model, { [experiment]: reverse ? rows.toReversed() : rows });
    const result = await expectItem(model, {
      ...unknownWindow,
      sourceReason: false,
      repositories: [repo],
    });
    expect(result.reason).toContain("example/current#31");
  });
}
