import { expect, test } from "bun:test";
import { routeRunner } from "../../http";
import { type Model, surfaceStepBudgetMs } from "../../model";
import { migrate } from "../../model/schema";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import type { SurfaceDependencies } from "../../surface-modules";
import { type Experiment, experimentSchema } from "./contract";
import { migrations, routes } from "./index";
import { mergeFactsRefresh } from "./merge-facts";
import { answering, commitRow, coverage, mergeRow, type Raw } from "./merge-facts.fixture";
import { day, experimentModel, fixtureProject } from "./read.fixture";
import { withSettings } from "./settings.fixture";

const readPath = "Sample/Read.lean";
const survivorPath = "Sample/Surviving.lean";
const repo = "example/current";
const earlierName = "example/Alpha";
const laterName = "example/Zed";
const revisionTime = "2026-12-26 01:00:00.000";
const experiment = "linux-exp-a";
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
  ["comparison unavailable", [comparisonUnavailable, comparisonUnavailable], unknown],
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
      model.db.run("UPDATE experiment_merge_facts SET comparison = NULL");
    if (mode === "legacy") {
      model.db.run("UPDATE experiment_merge_facts SET segment = json_remove(segment, '$[3]')");
      model.db.run("UPDATE experiment_merge_files SET segment = json_remove(segment, '$[3]')");
      model.db.run("UPDATE experiment_merge_coverage SET segment = json_remove(segment, '$[3]')");
    }
  }
  await expectItem(model, expected, [experiment], mode === "saved" && expected.kind === "unknown");
}

async function readItem(model: Model, ids: string[]) {
  const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
    routeRunner(routes({ model } as unknown as SurfaceDependencies))
  );
  const query = new URLSearchParams(window);
  for (const id of ids) query.append("experiment", id);
  const response = await runner.run(
    new Request(`http://activity.test/api/experiment?${query}`),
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

async function expectItem(
  model: Model,
  expected: Expected,
  ids = [experiment],
  pushNeedsRefresh = false
) {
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
    changedPaths: expected.changedPaths,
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
              ...(pushNeedsRefresh ? { changedPathsReason: expect.any(String) } : {}),
            },
          ],
  });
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
  ["single measure", [complete()], proved],
  ["two agreeing measures", [complete(), complete()], unknown],
  ["two different counts", [complete(), complete(proof(2))], unknown],
  [
    "equal file counts with different declarations",
    [complete(withDefinition(1)), complete(withDefinition(2))],
    unknown,
  ],
  [
    "one named and one unnamed measure",
    [{ ...complete(withDefinition(1)), measure: null }, complete(withDefinition(2))],
    unknown,
  ],
  [
    "two names for one repository",
    [
      { ...complete(), repo: laterName },
      { ...complete(), repo: earlierName },
    ],
    { ...unknown, repo: "example/Alpha" },
  ],
];
for (const [name, observations, expected] of beforeComparison)
  test(`saved without the file comparison, ${name}`, () =>
    checkItem(observations, expected, "saved"));

test("earlier saved segment keys keep their filename-based verdict and paths", () =>
  checkItem(
    [
      { evidence: "complete", files: [proof(1, "Sample/Read/Proof.lean")] },
      {
        evidence: "complete",
        files: [proof(1, "Sample/Write/Proof.lean")],
        registrationVersion: "4",
      },
    ],
    {
      ...proved,
      changedPaths: [
        { path: "Sample/Read/Proof.lean", reason: null },
        { path: "Sample/Write/Proof.lean", reason: null },
      ],
    },
    "legacy"
  ));

const legacyRead = "Sample/Read/Proof.lean";
const legacyWrite = "Sample/Write/Proof.lean";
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
    unknown,
    unknown,
    [proved, proved],
  ],
  ["agreeing declarations", complete(), complete(), unknown, proved, [proved, proved]],
  [
    "different repository names and registrations",
    { ...complete(), repo: laterName },
    { ...complete(proof(1, survivorPath)), repo: earlierName, registrationVersion: "4" },
    { ...unknown, repo: earlierName, repositories: [earlierName, laterName] },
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
    { files: [proof(1, legacyRead)], evidence: "complete" },
    { files: [proof(1, legacyWrite)], evidence: "complete" },
    {
      ...proved,
      changedPaths: [
        { path: legacyRead, reason: null },
        { path: legacyWrite, reason: null },
      ],
    },
    {
      ...proved,
      changedPaths: [
        { path: legacyRead, reason: null },
        { path: legacyWrite, reason: null },
      ],
    },
    [
      { ...proved, changedPaths: [{ path: legacyRead, reason: null }] },
      { ...proved, changedPaths: [{ path: legacyWrite, reason: null }] },
    ],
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
      model.db.run("UPDATE experiment_merge_facts SET comparison = NULL");
      await expectItem(model, expectedSingle, single);
      await expectItem(model, before, selection, before.kind === "unknown");
      await refresh(model, answers);
      await expectItem(model, expectedSingle, single);
      await expectItem(model, after, selection);
    });
  }
}

test("an unknown saved direct push explains withheld paths without affecting merge totals", async () => {
  using model = experimentModel();
  launchSecondExperiment(model);
  const answers = {
    [experiment]: rowsOf([complete()]).filter(({ kind }) => kind !== "merge"),
    [secondExperiment]: rowsOf([complete()], secondExperiment).filter(
      ({ kind }) => kind !== "merge"
    ),
  };
  const selection = [experiment, secondExperiment];
  await refresh(model, answers);
  model.db.run("UPDATE experiment_merge_facts SET comparison = NULL");
  const before = await readItem(model, selection);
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
        changedPathsReason: expect.any(String),
      },
    ],
  });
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
});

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
