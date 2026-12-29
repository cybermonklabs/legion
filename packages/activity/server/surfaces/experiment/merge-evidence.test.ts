import { expect, test } from "bun:test";
import { routeRunner } from "../../http";
import { surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import type { SurfaceDependencies } from "../../surface-modules";
import { type Experiment, experimentSchema } from "./contract";
import { routes } from "./index";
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

function rowsOf(observations: Observation[]) {
  return observations.flatMap((observation, index) => {
    const source = {
      measure:
        observation.measure === undefined
          ? ["proofs", "reviews", "changes"][index]
          : observation.measure,
      experimentId: experiment,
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

async function checkItem(
  observations: Observation[],
  expected: Expected,
  mode: "listed" | "reversed" | "saved" | "legacy"
) {
  const rows = rowsOf(observations);
  using model = experimentModel();
  const { store } = answering({ [experiment]: mode === "reversed" ? rows.toReversed() : rows });
  const signal = new AbortController().signal;
  const cut = { ...day, previous: null, observedAt: day.to + 300_000 };
  const prepared = await prepareSurfaces(
    model.db,
    [mergeFactsRefresh(store, fixtureProject)],
    cut,
    signal,
    surfaceStepBudgetMs
  );
  writeSurfaces(model.db, prepared, "g", cut.observedAt, surfaceStepBudgetMs);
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
  const runner = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
    routeRunner(routes({ model } as unknown as SurfaceDependencies))
  );
  const query = new URLSearchParams({ experiment, ...window });
  const response = await runner.run(
    new Request(`http://activity.test/api/experiment?${query}`),
    "tester",
    signal
  );
  expect(response.status).toBe(200);
  const { delivered, sources, receipt } = experimentSchema.parse(JSON.parse(response.body));
  const source = sources.merges;
  expect(receipt.window).toEqual(window);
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
      version: "v1",
      publishedAt: "2026-12-27T00:02:00.000Z",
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
  if (expected.sourceReason) expect(source.reason).toBe(delivered.reason);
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
    { ...proved, repo: "example/Alpha" },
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
