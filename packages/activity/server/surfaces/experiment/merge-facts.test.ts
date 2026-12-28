import type { Database } from "bun:sqlite";
import { beforeAll, describe, expect, test } from "bun:test";
import { routeRunner } from "../../http";
import { migrate, openModel, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Experiment } from "./contract";
import { readGraded } from "./graded";
import { migrations, routes } from "./index";
import { mergeFactsRefresh } from "./merge-facts";
import { mergeFactsSurface, readMerges } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const cut = { from: at("2026-12-24T00:20:00Z"), to: at("2026-12-27T06:00:00Z"), previous: null };
const longCut = {
  from: at("2026-12-19T06:20:00Z"),
  to: at("2026-12-27T06:40:00Z"),
  previous: null,
};
const project = "LINUX";
const experiment = "exp-one";
const runKey = "one-launch-1";
const repo = "acme/linux-exp-one";
const launched = '["experiment_path"]';
const proofDrop = [
  {
    old_path: "Linux/A/Proof.lean",
    new_path: "Linux/A/Proof.lean",
    status: "modified",
    before_count: 1,
    after_count: 0,
    complete: 1,
  },
];

type Raw = Record<string, unknown>;
const coverage = (fields: Raw = {}): Raw => ({
  kind: "coverage",
  project,
  experimentId: experiment,
  runKey,
  measure: "proofs",
  registrationVersion: "1",
  repositoryId: 4001,
  repo,
  version: "v1",
  runAt: "2026-12-27 05:00:00.000",
  coveredFrom: "2026-12-19 00:00:00.000",
  coveredUntil: "2026-12-27 06:00:00.000",
  extendedAt: "2026-12-27 05:00:00.000",
  state: "complete",
  reason: null,
  sha: null,
  firstParent: null,
  pr: null,
  prState: null,
  mergedAt: null,
  committedAt: null,
  evidence: null,
  files: [],
  ...fields,
});
const mergeRow = (sha: string, pr: number | null, mergedAt: string | null, fields: Raw = {}) =>
  coverage({
    kind: "merge",
    coveredFrom: null,
    coveredUntil: null,
    extendedAt: null,
    state: null,
    sha,
    firstParent: `${sha}^`,
    pr,
    mergedAt,
    evidence: "complete",
    files: proofDrop,
    ...fields,
  });
const commitRow = (sha: string, prState: string, committedAt: string | null) =>
  mergeRow(sha, null, null, { kind: "commit", prState, committedAt });

function model(
  members: readonly (string | readonly [string, string])[] = [experiment],
  db = openModel(":memory:", migrations).db
) {
  for (const [index, entry] of members.entries()) {
    const [id, evidence] = typeof entry === "string" ? [entry, launched] : entry;
    db.run(
      "INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, ?)",
      [id, `s${index}`, from, evidence]
    );
  }
  return db;
}

async function refreshed(
  db: Database,
  store: StoreReader,
  { scope = [experiment], over = cut }: { scope?: readonly string[]; over?: typeof cut } = {}
) {
  const prepared = await prepareSurfaces(
    db,
    [mergeFactsRefresh(store, project)],
    over,
    new AbortController().signal,
    surfaceStepBudgetMs
  );
  writeSurfaces(db, prepared, "g1", over.to, surfaceStepBudgetMs);
  return readMerges(db, scope, from, to, "g1", project).delivered;
}

function answering(answers: Record<string, Raw[]> | ((params: Params) => Raw[])) {
  const reads: { sql: string; params: Params }[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    reads.push({ sql, params });
    const rows =
      typeof answers === "function"
        ? answers(params)
        : (answers[String(params.experiment_id)] ?? []);
    for (const raw of rows) yield decode(raw);
  };
  return { reads, store };
}

const counts = (delivered: Experiment["delivered"]) => ({
  merges: delivered.merges,
  proofs: delivered.proofs,
  unknown: delivered.unknown,
});
const unknownCounts = { merges: null, proofs: null, unknown: null };
const numbers = (delivered: Experiment["delivered"]) => delivered.pulls.map((pull) => pull.number);

describe("the merge facts step, through a recording store", () => {
  test("asks the scoped read once for each piece of at most 168 whole hours of each experiment whose ID it takes, by project and experiment ID alone", async () => {
    const { reads, store } = answering({});
    await refreshed(
      model([
        "exp-one",
        ["linux-exp-one", '["experiment_repository"]'],
        ["mixed", launched],
        ["mixed", '["experiment_repository"]'],
        "a",
        "exp-two",
      ]),
      store,
      { over: longCut }
    );
    const pieces: [string, string][] = [
      ["2026-12-19 06:00:00.000", "2026-12-26 06:00:00.000"],
      ["2026-12-26 06:00:00.000", "2026-12-27 06:00:00.000"],
    ];
    const asked = reads.map(({ sql, params }) => ({
      objects: [...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))],
      params,
    }));
    expect(asked.sort((a, b) => JSON.stringify(a).localeCompare(JSON.stringify(b)))).toEqual(
      ["exp-one", "exp-two"].flatMap((id) =>
        pieces.map(([since, until]) => ({
          objects: ["events.experiment_merge_facts_scoped"],
          params: { project, experiment_id: id, since, until },
        }))
      )
    );
  });

  test("runs at most four reads at once", async () => {
    let open = 0;
    let most = 0;
    const store: StoreReader = async function* () {
      open += 1;
      most = Math.max(most, open);
      await Promise.resolve();
      open -= 1;
      yield* [];
    };
    const ids = ["exp-a", "exp-b", "exp-c", "exp-d", "exp-e", "exp-f"];
    await refreshed(model(ids), store, { scope: ids, over: longCut });
    expect(most).toBe(4);
  });

  test("a covered answer with one matched merge counts it, with its times read from the store's text", async () => {
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([
      counts(delivered),
      delivered.pulls.map((pull) => [pull.number, pull.mergedAt]),
    ]).toEqual([{ merges: 1, proofs: 1, unknown: 0 }, [[7, "2026-12-25T10:00:00.000Z"]]]);
  });

  const disagreements: [string, Raw[]][] = [
    [
      "a row names another project",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { project: "OTHER" })],
    ],
    [
      "a row names another experiment ID",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { experimentId: "exp-two" })],
    ],
    [
      "a row names no repository ID",
      [
        coverage({ repositoryId: null }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: null }),
      ],
    ],
    [
      "a row names repository ID 0",
      [
        coverage({ repositoryId: 0 }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: 0 }),
      ],
    ],
    [
      "the rows name an empty run key",
      [coverage({ runKey: "" }), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { runKey: "" })],
    ],
    [
      "the rows name two run keys",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { runKey: "one-launch-2" })],
    ],
    [
      "the rows name an empty publication",
      [coverage({ version: "" }), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { version: "" })],
    ],
    [
      "the rows name two publications",
      [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { version: "v2" })],
    ],
    [
      "the rows name two publication times",
      [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", { runAt: "2026-12-27 04:00:00.000" }),
      ],
    ],
    [
      "a segment has two coverage rows",
      [
        coverage(),
        coverage({ coveredUntil: "2026-12-26 00:00:00.000" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
      ],
    ],
  ];
  test.each(disagreements)(
    "an answer where %s does not agree: the merges are unknown, with the reason that the rows of one answer do not agree",
    async (_, rows) => {
      const delivered = await refreshed(model(), answering({ [experiment]: rows }).store);
      expect([counts(delivered), delivered.reason?.includes("do not agree")]).toEqual([
        unknownCounts,
        true,
      ]);
    }
  );

  test("its control: an answer whose rows agree, over two segments, is counted", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        coverage({ repositoryId: 4002, repo: "acme/helper" }),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m2", 3, "2026-12-25 11:00:00.000", { repositoryId: 4002, repo: "acme/helper" }),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual({ merges: 2, proofs: 2, unknown: 0 });
  });

  test("a merge of a source the answer recorded no coverage for leaves the merges unknown, with a reason that no coverage was recorded for that source", async () => {
    const helper = { repositoryId: 4002, repo: "acme/helper" };
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m2", 3, "2026-12-25 11:00:00.000", helper),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect([
      counts(delivered),
      delivered.reason?.includes("no coverage"),
      delivered.reason?.includes(helper.repo),
      delivered.reason?.includes("do not agree"),
      delivered.repositories.map((source) => source.repo),
    ]).toEqual([unknownCounts, true, true, false, [helper.repo, repo]]);
  });

  test("an empty answer names no source for the experiment: the merges are unknown, never 0, and no source is disclosed", async () => {
    const delivered = await refreshed(model(), answering({}).store);
    expect([
      counts(delivered),
      delivered.reason?.includes("names no source"),
      delivered.repositories,
    ]).toEqual([unknownCounts, true, []]);
  });

  test("one launch whose experiment ID and run key differ is consistent: its merges count under the experiment, with the run key for audit", async () => {
    const pine = { experimentId: "pine-two", runKey: "pt-launch-7" };
    const { store } = answering({
      "pine-two": [coverage(pine), mergeRow("m1", 7, "2026-12-25 10:00:00.000", pine)],
    });
    const delivered = await refreshed(model(["pine-two"]), store, { scope: ["pine-two"] });
    expect([
      counts(delivered),
      delivered.pulls.map((pull) => pull.runKey),
      delivered.repositories,
    ]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["pt-launch-7"],
      [{ repo, repositoryId: 4001, runKey: "pt-launch-7" }],
    ]);
  });

  test("two segments of one run that both name one merge revision count it once", async () => {
    const renamed = { repo: "acme/old-name", registrationVersion: "0" };
    const { store } = answering({
      [experiment]: [
        coverage(),
        coverage(renamed),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000", renamed),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual({ merges: 1, proofs: 1, unknown: 0 });
  });

  test("two experiments of one scope sharing a repository and a pull request count it once", async () => {
    const two = { experimentId: "exp-two", runKey: "two-launch-1" };
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
      "exp-two": [coverage(two), mergeRow("m1", 7, "2026-12-25 10:00:00.000", two)],
    });
    const scope = [experiment, "exp-two"];
    expect(counts(await refreshed(model(scope), store, { scope }))).toEqual({
      merges: 1,
      proofs: 1,
      unknown: 0,
    });
  });

  describe("two launches of one repository, each with its own experiment ID", () => {
    const studies = () => {
      const { store } = answering({
        "study-a": [
          coverage({ experimentId: "study-a", runKey: "a-launch-1" }),
          mergeRow("m1", 1, "2026-12-25 10:00:00.000", {
            experimentId: "study-a",
            runKey: "a-launch-1",
          }),
        ],
        "study-b": [
          coverage({ experimentId: "study-b", runKey: "b-launch-1" }),
          mergeRow("m2", 2, "2026-12-25 11:00:00.000", {
            experimentId: "study-b",
            runKey: "b-launch-1",
          }),
        ],
      });
      return store;
    };

    test("each scope alone shows only its own merge, and its grades read unknown", async () => {
      const db = model(["study-a", "study-b"]);
      await refreshed(db, studies(), { scope: [] });
      const alone = (id: string) => ({
        pulls: numbers(readMerges(db, [id], from, to, "g1", project).delivered),
        grades: readGraded(db, [id], from, to, "acme").functionsAdded,
      });
      expect([alone("study-a"), alone("study-b")]).toEqual([
        { pulls: [1], grades: null },
        { pulls: [2], grades: null },
      ]);
    });
  });

  test("a missing grade reads unknown with a reason, never 0, whether or not the merges are known", async () => {
    const unread = model();
    await refreshed(unread, answering({}).store);
    const known = model();
    const merges = await refreshed(
      known,
      answering({
        [experiment]: [coverage(), mergeRow("m1", 1, "2026-12-25 10:00:00.000")],
      }).store
    );
    const grades = (db: Database) => {
      const graded = readGraded(db, [experiment], from, to, "acme");
      return {
        functions: graded.functionsAdded,
        points: graded.pointsAdded,
        reasoned: typeof graded.reason === "string" && graded.reason.length > 0,
      };
    };
    const unknownGrades = { functions: null, points: null, reasoned: true };
    expect([merges.merges, grades(unread), grades(known)]).toEqual([
      1,
      unknownGrades,
      unknownGrades,
    ]);
  });

  test("a window across two pieces gives the merges of both, each counted once", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer =
      (second: Raw = {}) =>
      (params: Params) =>
        params.since === split
          ? [
              coverage({ coveredFrom: split, ...second }),
              mergeRow("m2", 8, "2026-12-26 10:00:00.000"),
            ]
          : [coverage({ coveredUntil: split }), mergeRow("m1", 7, "2026-12-25 10:00:00.000")];
    const both = await refreshed(model(), answering(answer()).store, { over: longCut });
    const partial = await refreshed(model(), answering(answer({ state: "partial" })).store, {
      over: longCut,
    });
    expect({
      both: [counts(both), numbers(both)],
      partial: counts(partial),
    }).toEqual({
      both: [{ merges: 2, proofs: 2, unknown: 0 }, [7, 8]],
      partial: unknownCounts,
    });
  });

  test("two pull requests for one merge commit make that merge unknown", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 8, "2026-12-25 10:00:00.000"),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => [pull.number, pull.kind])]).toEqual([
      { merges: 1, proofs: null, unknown: 1 },
      [[null, "unknown"]],
    ]);
  });

  const renamed = { repositoryId: 4001, repo: "acme/old-name", registrationVersion: "0" };
  const places: [string, (second: number) => Record<string, Raw[]>][] = [
    [
      "one segment",
      (second) => ({
        [experiment]: [
          coverage(),
          mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
          mergeRow("m2", second, "2026-12-25 11:00:00.000"),
        ],
      }),
    ],
    [
      "two segments of one repository",
      (second) => ({
        [experiment]: [
          coverage(),
          coverage(renamed),
          mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
          mergeRow("m2", second, "2026-12-25 11:00:00.000", renamed),
        ],
      }),
    ],
    [
      "two experiments of the scope",
      (second) => ({
        [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
        "exp-two": [
          coverage({ experimentId: "exp-two", runKey: "two-launch-1" }),
          mergeRow("m2", second, "2026-12-25 11:00:00.000", {
            experimentId: "exp-two",
            runKey: "two-launch-1",
          }),
        ],
      }),
    ],
  ];
  test.each(places)(
    "two merge commits for one pull request make both unknown, in %s; one commit each for two pull requests counts both",
    async (_, answers) => {
      const scope = Object.keys(answers(7));
      const read = async (second: number) =>
        counts(await refreshed(model(scope), answering(answers(second)).store, { scope }));
      expect({ one: await read(7), two: await read(8) }).toEqual({
        one: { merges: 2, proofs: null, unknown: 2 },
        two: { merges: 2, proofs: 2, unknown: 0 },
      });
    }
  );

  test("two merge times for one merge make every period unknown", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 7, "2026-12-25 11:00:00.000"),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("a missing merge time is filled from a row of the same pull request and merge commit", async () => {
    const { store } = answering({
      [experiment]: [
        coverage(),
        mergeRow("m1", 7, null),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
      ],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => pull.mergedAt)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["2026-12-25T10:00:00.000Z"],
    ]);
  });

  test("no receipt time stands in for a missing merge time: the merge could fall in any period", async () => {
    const { store } = answering({ [experiment]: [coverage(), mergeRow("m1", 7, null)] });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("two rows of one merge commit whose files or evidence differ leave its kind unknown, in either order", async () => {
    const proof = mergeRow("m1", 7, "2026-12-25 10:00:00.000");
    const kept = mergeRow("m1", 7, "2026-12-25 10:00:00.000", {
      files: [{ ...proofDrop[0], before_count: 2, after_count: 2 }],
    });
    const incomplete = mergeRow("m1", 7, "2026-12-25 10:00:00.000", { evidence: "incomplete" });
    const kinds = [];
    for (const rows of [
      [proof, kept],
      [kept, proof],
      [proof, incomplete],
      [incomplete, proof],
    ]) {
      const delivered = await refreshed(
        model(),
        answering({ [experiment]: [coverage(), ...rows] }).store
      );
      kinds.push(delivered.pulls.map((pull) => pull.kind));
    }
    expect(kinds).toEqual([["unknown"], ["unknown"], ["unknown"], ["unknown"]]);
  });

  test("its control: two rows of one merge commit that agree keep its kind", async () => {
    const proof = mergeRow("m1", 7, "2026-12-25 10:00:00.000");
    const delivered = await refreshed(
      model(),
      answering({ [experiment]: [coverage(), proof, proof] }).store
    );
    expect(delivered.pulls.map((pull) => pull.kind)).toEqual(["proof"]);
  });

  test("a merge with no pull request number is a merge of unknown kind", async () => {
    const { store } = answering({
      [experiment]: [coverage(), mergeRow("m1", null, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => [pull.number, pull.kind])]).toEqual([
      { merges: 1, proofs: null, unknown: 1 },
      [[null, "unknown"]],
    ]);
  });

  test("a direct push is listed beside the merges, also one with no commit time, and an unresolved commit touching a proof file leaves the proofs unknown", async () => {
    const direct = await refreshed(
      model(),
      answering({
        [experiment]: [
          coverage(),
          commitRow("d1", "direct", "2026-12-25 12:00:00.000"),
          commitRow("d2", "direct", null),
        ],
      }).store
    );
    const unresolved = await refreshed(
      model(),
      answering({ [experiment]: [coverage(), commitRow("u1", "none", "2026-12-25 12:00:00.000")] })
        .store
    );
    expect({
      direct: [
        counts(direct),
        direct.commits.map((change) => [change.sha, change.committedAt, change.kind]),
      ],
      unresolved: [counts(unresolved), unresolved.commits],
    }).toEqual({
      direct: [
        { merges: 0, proofs: 0, unknown: 0 },
        [
          ["d2", null, "proof"],
          ["d1", "2026-12-25T12:00:00.000Z", "proof"],
        ],
      ],
      unresolved: [{ merges: 0, proofs: null, unknown: 0 }, []],
    });
  });

  test("a commit with no time, in an answer outside the window whose rows name no positive repository ID, is not listed, and the route answers", async () => {
    const split = "2026-12-26 06:00:00.000";
    const answer = (repositoryId: number | null) => (params: Params) =>
      params.since === split
        ? [coverage({ coveredFrom: split })]
        : [
            coverage({ repositoryId, coveredUntil: split }),
            mergeRow("d1", null, null, {
              kind: "commit",
              prState: "direct",
              committedAt: null,
              repositoryId,
            }),
          ];
    const route = async (repositoryId: number | null) => {
      const opened = openModel(":memory:", migrations);
      opened.db.run(
        `UPDATE generation SET id = 'g1', start_at = ?1, end_at = ?2, observed_at = ?2,
          published_at = ?2, session_spans_generation_id = 'g1', work_sums_generation_id = 'g1',
          uncounted_work_generation_id = 'g1'`,
        [longCut.from, longCut.to]
      );
      await refreshed(model([experiment], opened.db), answering(answer(repositoryId)).store, {
        over: longCut,
      });
      const saved = process.env.ACTIVITY_EXPERIMENT_PROJECT;
      process.env.ACTIVITY_EXPERIMENT_PROJECT = project;
      try {
        const dependencies: Pick<SurfaceDependencies, "model"> = { model: opened };
        const runner = routeRunner(routes(dependencies as SurfaceDependencies));
        const result = await runner.run(
          new Request(
            `http://activity/api/experiment?experiment=${experiment}&from=2026-12-26T12:00:00.000Z&to=2026-12-27T00:00:00.000Z`
          ),
          "test",
          new AbortController().signal
        );
        const body = result.status === 200 ? (JSON.parse(String(result.body)) as Experiment) : null;
        return [
          result.status,
          body?.delivered.merges,
          body?.delivered.commits.map((change) => [change.sha, change.repositoryId]),
        ];
      } finally {
        if (saved === undefined) delete process.env.ACTIVITY_EXPERIMENT_PROJECT;
        else process.env.ACTIVITY_EXPERIMENT_PROJECT = saved;
        opened.close();
      }
    };
    expect({ none: await route(null), zero: await route(0), named: await route(4001) }).toEqual({
      none: [200, 0, []],
      zero: [200, 0, []],
      named: [200, 0, [["d1", 4001]]],
    });
  });

  test("a row the step cannot read fails the step, and the section reads unknown with the time of the failure", async () => {
    const { store } = answering({ [experiment]: [coverage({ kind: "merge" })] });
    const delivered = await refreshed(model(), store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("27 Dec, 06:00 UTC");
  });
});

describe("a read model that applied an earlier experiment.003", () => {
  const before005 = `
    CREATE TABLE experiment_merge_reads (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL,
      requested_until INTEGER NOT NULL,
      consistent INTEGER NOT NULL CHECK (consistent IN (0, 1)),
      run_key TEXT, version TEXT, run_at INTEGER,
      PRIMARY KEY (experiment_id, requested_since)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE experiment_merge_coverage (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
      repository_id INTEGER, repo TEXT NOT NULL, registration_version TEXT, measure TEXT,
      covered_from INTEGER, covered_until INTEGER, extended_at INTEGER, state TEXT, reason TEXT,
      PRIMARY KEY (experiment_id, requested_since, segment)
    ) WITHOUT ROWID, STRICT;
    CREATE TABLE experiment_merge_facts (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
      sha TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('merge', 'commit')),
      repository_id INTEGER, repo TEXT NOT NULL, number INTEGER, merged_at INTEGER,
      attribution TEXT
        CHECK (attribution IN ('matched', 'unattributed', 'times', 'shas')),
      pr_state TEXT, committed_at INTEGER, evidence TEXT NOT NULL,
      CHECK ((kind = 'merge') = (attribution IS NOT NULL AND pr_state IS NULL)),
      PRIMARY KEY (experiment_id, requested_since, segment, sha, kind)
    ) WITHOUT ROWID, STRICT;
    CREATE INDEX experiment_merge_facts_merged ON experiment_merge_facts (merged_at);
    CREATE TABLE experiment_merge_files (
      experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
      sha TEXT NOT NULL, kind TEXT NOT NULL,
      old_path TEXT, new_path TEXT, status TEXT NOT NULL,
      sorry_before INTEGER, sorry_after INTEGER,
      complete INTEGER NOT NULL CHECK (complete IN (0, 1))
    ) STRICT;
    CREATE INDEX experiment_merge_files_commit
      ON experiment_merge_files (experiment_id, requested_since, segment, sha, kind);
  `;
  const withBefore005 = () =>
    openModel(
      ":memory:",
      migrations.flatMap((migration) =>
        migration.id === "experiment.005"
          ? []
          : migration.id === "experiment.003"
            ? [{ ...migration, sql: before005 }]
            : [migration]
      )
    ).db;
  const indexes = (db: Database) =>
    db
      .query<{ name: string; sql: string }, []>(
        `SELECT name, sql FROM sqlite_schema
         WHERE type = 'index' AND tbl_name LIKE 'experiment_merge_%' AND sql IS NOT NULL
         ORDER BY name`
      )
      .all()
      .map(({ name, sql }) => [name, sql.replace(/\s+/g, " ")]);
  const earlier: [string, () => Database][] = [
    [
      "its first text, holding a merge row of that text",
      () => {
        const { db } = openModel(
          ":memory:",
          migrations.filter((migration) => migration.id !== "experiment.005")
        );
        db.run(
          "INSERT INTO experiment_merge_files (repo, number, adds_proof, paths) VALUES (?, 7, 1, ?)",
          [repo, '["Linux/A/Proof.lean"]']
        );
        return db;
      },
    ],
    [
      "the tables a model built before experiment.005 holds, with an answer of that model",
      () => {
        const db = withBefore005();
        db.run(
          `INSERT INTO experiment_merge_reads
             (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
           VALUES (?, ?, ?, 1, ?, 'v0', ?)`,
          [experiment, from, to, runKey, from]
        );
        return db;
      },
    ],
  ];
  test.each(earlier)(
    "upgrades from %s: the merges read unknown until the next refresh, which writes again and counts the merge its read gives",
    async (_, build) => {
      const db = model([experiment], build());
      db.run("INSERT INTO surface_preparations VALUES (?, 'g0', ?, NULL, NULL, NULL)", [
        mergeFactsSurface,
        cut.from,
      ]);
      migrate(db, migrations);
      const upgraded = readMerges(db, [experiment], from, to, "g0", project).delivered;
      const { store } = answering({
        [experiment]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
      });
      const delivered = await refreshed(db, store);
      expect([
        counts(upgraded),
        upgraded.reason === null,
        counts(delivered),
        numbers(delivered),
      ]).toEqual([unknownCounts, false, { merges: 1, proofs: 1, unknown: 0 }, [7]]);
    }
  );

  test("an upgrade from the tables a model built before experiment.005 keeps each of their indexes", () => {
    const db = withBefore005();
    const before = indexes(db);
    migrate(db, migrations);
    expect([before.length, indexes(db)]).toEqual([2, before]);
  });
});

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "merge-facts.test.ts: the stand-in view tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

const standinTables = `
  CREATE OR REPLACE TABLE events.standin_launches (
    project String, experiment_id String, run_key String, measure String
  ) ENGINE = MergeTree ORDER BY (project, experiment_id);
  CREATE OR REPLACE TABLE events.standin_merge_coverage (
    run_key String, repository_id UInt64, repo String, registration_version String,
    version String, committed UInt8,
    covered_from Nullable(DateTime64(3, 'UTC')), covered_until Nullable(DateTime64(3, 'UTC')),
    extended_at Nullable(DateTime64(3, 'UTC')), run_at DateTime64(3, 'UTC'),
    state LowCardinality(String), reason String
  ) ENGINE = MergeTree ORDER BY (run_key, version);
  CREATE OR REPLACE TABLE events.standin_merge_proofs (
    run_key String, repository_id UInt64, repo String, registration_version String,
    sha String, first_parent String, pr_state LowCardinality(String), pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')), committed_at Nullable(DateTime64(3, 'UTC')),
    evidence LowCardinality(String),
    files Array(Tuple(old_path String, new_path String, status LowCardinality(String),
      before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8)),
    run_at DateTime64(3, 'UTC'), version String
  ) ENGINE = MergeTree ORDER BY (run_key, sha, version)`;

const fileType = `Array(Tuple(old_path String, new_path String, status String,
  before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8))`;
const factTime = "if(f.pr_state = 'matched', f.merged_at, f.committed_at)";
const standinView = `
  CREATE OR REPLACE VIEW events.experiment_merge_facts_scoped AS
  WITH launch AS (
    SELECT project, experiment_id, run_key, measure FROM events.standin_launches
    WHERE project = {project:String} AND experiment_id = {experiment_id:String}
  ),
  chosen AS (
    SELECT c.run_key AS run_key, argMax(c.version, c.run_at) AS version
    FROM events.standin_merge_coverage AS c
    WHERE c.run_key IN (SELECT run_key FROM launch) AND c.committed = 1
    GROUP BY c.run_key
  )
  SELECT 'coverage' AS kind, l.project AS project, l.experiment_id AS experiment_id,
    l.run_key AS run_key, l.measure AS measure, c.registration_version AS registration_version,
    c.repository_id AS repository_id, c.repo AS repo, c.version AS version, c.run_at AS run_at,
    c.covered_from AS covered_from, c.covered_until AS covered_until,
    c.extended_at AS extended_at, CAST(c.state AS Nullable(String)) AS state,
    CAST(nullIf(c.reason, '') AS Nullable(String)) AS reason,
    CAST(NULL AS Nullable(String)) AS sha, CAST(NULL AS Nullable(String)) AS first_parent,
    CAST(NULL AS Nullable(UInt64)) AS pr, CAST(NULL AS Nullable(String)) AS pr_state,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS merged_at,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS committed_at,
    CAST(NULL AS Nullable(String)) AS evidence, CAST([] AS ${fileType}) AS files
  FROM events.standin_merge_coverage AS c
  INNER JOIN launch AS l ON l.run_key = c.run_key
  INNER JOIN chosen ON chosen.run_key = c.run_key AND chosen.version = c.version
  UNION ALL
  SELECT if(f.pr_state = 'matched', 'merge', 'commit'), l.project, l.experiment_id, l.run_key,
    l.measure, f.registration_version, f.repository_id, f.repo, f.version, f.run_at,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))), CAST(NULL AS Nullable(String)),
    CAST(NULL AS Nullable(String)), CAST(f.sha AS Nullable(String)),
    CAST(f.first_parent AS Nullable(String)), if(f.pr_state = 'matched', f.pr, NULL),
    if(f.pr_state = 'matched', NULL, CAST(f.pr_state AS Nullable(String))),
    if(f.pr_state = 'matched', f.merged_at, NULL), if(f.pr_state = 'matched', NULL, f.committed_at),
    CAST(f.evidence AS Nullable(String)), CAST(f.files AS ${fileType})
  FROM events.standin_merge_proofs AS f
  INNER JOIN launch AS l ON l.run_key = f.run_key
  INNER JOIN chosen ON chosen.run_key = f.run_key AND chosen.version = f.version
  WHERE ${factTime} IS NULL
    OR (assumeNotNull(${factTime}) >= {since:DateTime64(3, 'UTC')}
      AND assumeNotNull(${factTime}) < {until:DateTime64(3, 'UTC')})`;

async function statement(sql: string) {
  const response = await fetch(clickhouse ?? "", { method: "POST", body: sql });
  if (!response.ok) throw new Error(`ClickHouse refused the stand-in: ${await response.text()}`);
}

interface StandinMerge {
  sha: string;
  pr: number | null;
  mergedAt: string | null;
  evidence?: string;
  before?: number;
  after?: number;
}

interface Publication {
  runKey?: string;
  repositoryId?: number;
  version: string;
  committed: boolean;
  runAt: string;
  state?: string;
  reason?: string;
  coveredFrom?: string;
  coveredUntil?: string;
  merges?: StandinMerge[];
}

interface Launch {
  project?: string;
  experimentId?: string;
  runKey?: string;
}

const sqlTime = (isoTime: string) => `'${isoTime.replace("T", " ").replace("Z", "")}'`;

async function published(publications: readonly Publication[], launches: readonly Launch[] = [{}]) {
  for (const table of [
    "events.standin_launches",
    "events.standin_merge_coverage",
    "events.standin_merge_proofs",
  ])
    await statement(`TRUNCATE TABLE ${table}`);
  for (const launch of launches)
    await statement(`INSERT INTO events.standin_launches VALUES ('${launch.project ?? project}',
      '${launch.experimentId ?? experiment}', '${launch.runKey ?? runKey}', 'proofs')`);
  for (const publication of publications) {
    const key = publication.runKey ?? runKey;
    const repositoryId = publication.repositoryId ?? 4001;
    await statement(`INSERT INTO events.standin_merge_coverage VALUES ('${key}', ${repositoryId},
      '${repo}', '1', '${publication.version}', ${publication.committed ? 1 : 0},
      ${sqlTime(publication.coveredFrom ?? "2026-12-19T00:00:00Z")},
      ${sqlTime(publication.coveredUntil ?? "2026-12-27T06:00:00Z")}, NULL,
      ${sqlTime(publication.runAt)}, '${publication.state ?? "complete"}',
      '${publication.reason ?? ""}')`);
    for (const merge of publication.merges ?? [])
      await statement(`INSERT INTO events.standin_merge_proofs VALUES ('${key}', ${repositoryId},
        '${repo}', '1', '${merge.sha}', '${merge.sha}^', 'matched', ${merge.pr ?? "NULL"},
        ${merge.mergedAt === null ? "NULL" : sqlTime(merge.mergedAt)}, NULL,
        '${merge.evidence ?? "complete"}',
        [('Linux/A/Proof.lean', 'Linux/A/Proof.lean', 'modified', ${merge.before ?? 1}, ${merge.after ?? 0}, 1)],
        ${sqlTime(publication.runAt)}, '${publication.version}')`);
  }
}

const viaStore = (db = model(), options: { scope?: readonly string[]; over?: typeof cut } = {}) =>
  refreshed(db, createReader({ TRANSCRIPT_STORE_URL: clickhouse }), options);

describe.skipIf(!clickhouse)("the merge facts step against a stand-in of the scoped read", () => {
  beforeAll(async () => {
    await statement("CREATE DATABASE IF NOT EXISTS events");
    await statement("CREATE DATABASE IF NOT EXISTS transcripts");
    for (const table of standinTables.split(";")) await statement(table);
    await statement(standinView);
  }, 30_000);

  test("of several committed publications, the latest whole one gives the merge's files, not an earlier one", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        merges: [{ sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z", before: 0, after: 0 }],
      },
      {
        version: "v2",
        committed: true,
        runAt: "2026-12-27T03:00:00Z",
        merges: [{ sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z", before: 1, after: 0 }],
      },
    ]);
    const delivered = await viaStore();
    expect([counts(delivered), delivered.pulls.map((pull) => pull.kind)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["proof"],
    ]);
  });

  test("a newer incomplete publication does not hide a gap", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        coveredUntil: "2026-12-26T00:00:00Z",
      },
      { version: "v2", committed: false, runAt: "2026-12-27T03:00:00Z" },
    ]);
    expect(counts(await viaStore())).toEqual(unknownCounts);
  });

  test("a newer incomplete publication does not count its partial result", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        merges: [{ sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z" }],
      },
      {
        version: "v2",
        committed: false,
        runAt: "2026-12-27T03:00:00Z",
        merges: [
          { sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z" },
          { sha: "m2", pr: 8, mergedAt: "2026-12-25T11:00:00Z" },
        ],
      },
    ]);
    expect(counts(await viaStore())).toEqual({ merges: 1, proofs: 1, unknown: 0 });
  });

  test("no binding of the experiment in the project names no source: the merges are unknown, never 0, and no source is disclosed", async () => {
    await published(
      [{ version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" }],
      [{ project: "ANOTHER-PROJECT" }]
    );
    const delivered = await viaStore();
    expect([
      counts(delivered),
      delivered.reason?.includes("names no source"),
      delivered.repositories,
    ]).toEqual([unknownCounts, true, []]);
  });

  test("a state other than complete leaves the merges unknown, with the coverage row's reason", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        state: "partial",
        reason: "a late close reopened an earlier segment",
      },
    ]);
    const delivered = await viaStore();
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("a late close reopened an earlier segment");
  });

  test("covered_until before the period's end leaves the merges unknown", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        coveredUntil: "2026-12-26T23:00:00Z",
      },
    ]);
    expect(counts(await viaStore())).toEqual(unknownCounts);
  });

  test("its control: a complete publication that covers the window with no merge reads 0", async () => {
    await published([{ version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" }]);
    expect(counts(await viaStore())).toEqual({ merges: 0, proofs: 0, unknown: 0 });
  });

  test("a merge with incomplete evidence is a merge of unknown kind", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        merges: [{ sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z", evidence: "incomplete" }],
      },
    ]);
    expect(counts(await viaStore())).toEqual({ merges: 1, proofs: null, unknown: 1 });
  });

  test("a merge with no pull request number is a merge of unknown kind", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        merges: [{ sha: "m1", pr: null, mergedAt: "2026-12-25T10:00:00Z" }],
      },
    ]);
    expect(counts(await viaStore())).toEqual({ merges: 1, proofs: null, unknown: 1 });
  });

  test("one launch whose experiment ID and run key differ: its merges count under the experiment, with the run key for audit", async () => {
    await published(
      [
        {
          runKey: "pt-launch-7",
          version: "v1",
          committed: true,
          runAt: "2026-12-27T01:00:00Z",
          merges: [{ sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z" }],
        },
      ],
      [{ experimentId: "pine-two", runKey: "pt-launch-7" }]
    );
    const delivered = await viaStore(model(["pine-two"]), { scope: ["pine-two"] });
    expect([counts(delivered), delivered.pulls.map((pull) => pull.runKey)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["pt-launch-7"],
    ]);
  });

  test("two launches of one repository, each with its own experiment ID: each scope alone shows only its own merge, and its grades read unknown", async () => {
    await published(
      [
        {
          runKey: "a-launch-1",
          version: "va",
          committed: true,
          runAt: "2026-12-27T01:00:00Z",
          merges: [{ sha: "m1", pr: 1, mergedAt: "2026-12-25T10:00:00Z" }],
        },
        {
          runKey: "b-launch-1",
          version: "vb",
          committed: true,
          runAt: "2026-12-27T01:00:00Z",
          merges: [{ sha: "m2", pr: 2, mergedAt: "2026-12-25T11:00:00Z" }],
        },
      ],
      [
        { experimentId: "study-a", runKey: "a-launch-1" },
        { experimentId: "study-b", runKey: "b-launch-1" },
      ]
    );
    const db = model(["study-a", "study-b"]);
    await viaStore(db, { scope: [] });
    const alone = (id: string) => ({
      pulls: numbers(readMerges(db, [id], from, to, "g1", project).delivered),
      grades: readGraded(db, [id], from, to, "acme").functionsAdded,
    });
    expect([alone("study-a"), alone("study-b")]).toEqual([
      { pulls: [1], grades: null },
      { pulls: [2], grades: null },
    ]);
  });

  test("each piece of a long period is asked with its own UTC bounds, holds only its own merges, and a window across both counts each once", async () => {
    await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        merges: [
          { sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z" },
          { sha: "m2", pr: 8, mergedAt: "2026-12-26T10:00:00Z" },
        ],
      },
    ]);
    const db = model();
    const delivered = await viaStore(db, { over: longCut });
    const held = db
      .query<{ since: number; sha: string }, []>(
        "SELECT requested_since AS since, sha FROM experiment_merge_facts ORDER BY since, sha"
      )
      .all();
    expect([held, counts(delivered), numbers(delivered)]).toEqual([
      [
        { since: at("2026-12-19T06:00:00Z"), sha: "m1" },
        { since: at("2026-12-26T06:00:00Z"), sha: "m2" },
      ],
      { merges: 2, proofs: 2, unknown: 0 },
      [7, 8],
    ]);
  });

  test("a read the store refuses because the view does not exist (ClickHouse 46, an unknown table function) fails the step, and the section reads unknown with that reason and its time", async () => {
    await statement("DROP VIEW IF EXISTS events.experiment_merge_facts_scoped");
    try {
      const delivered = await viaStore();
      expect(counts(delivered)).toEqual(unknownCounts);
      expect(delivered.reason).toContain("ClickHouse 46");
      expect(delivered.reason).toContain("27 Dec, 06:00 UTC");
    } finally {
      await statement(standinView);
    }
  });
});
