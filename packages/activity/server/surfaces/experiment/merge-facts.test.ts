import type { Database } from "bun:sqlite";
import { beforeAll, describe, expect, test } from "bun:test";
import { openModel, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, writeSurfaces } from "../../model/surface-steps";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import type { Experiment } from "./contract";
import { migrations } from "./index";
import { mergeFactsRefresh } from "./merge-facts";
import { type ExperimentConfiguration, readMerges } from "./merges";

const at = (isoTime: string) => Date.parse(isoTime);
const from = at("2026-12-25T00:00:00Z");
const to = at("2026-12-27T00:00:00Z");
const cut = { from: at("2026-12-24T00:20:00Z"), to: at("2026-12-27T06:00:00Z"), previous: null };
const configured: ExperimentConfiguration = { owner: "acme", project: "LINUX" };
const repo = "acme/linux-exp-one";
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
  repositoryId: 4001,
  repo,
  version: "v1",
  runAt: "2026-12-27 05:00:00.000",
  walkFromExclusive: "a0",
  tipInclusive: "t1",
  coveredFrom: at("2026-12-20T00:00:00Z"),
  coveredUntil: at("2026-12-27T05:00:00Z"),
  extendedAt: at("2026-12-27T05:00:00Z"),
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
    walkFromExclusive: null,
    tipInclusive: null,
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

function model(experiments: readonly string[] = ["linux-exp-one"]) {
  const { db } = openModel(":memory:", migrations);
  for (const [index, id] of experiments.entries())
    db.run(
      "INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, '[]')",
      [id, `s${index}`, from]
    );
  return db;
}

async function refreshed(db: Database, store: StoreReader) {
  const prepared = await prepareSurfaces(
    db,
    [mergeFactsRefresh(store, "acme", "LINUX")],
    cut,
    new AbortController().signal,
    surfaceStepBudgetMs
  );
  writeSurfaces(db, prepared, "g1", cut.to, surfaceStepBudgetMs);
  return readMerges(db, ["linux-exp-one"], from, to, "g1", configured).delivered;
}

function answering(answers: Record<string, Raw[]>) {
  const reads: { sql: string; params: Params }[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    reads.push({ sql, params });
    for (const raw of answers[String(params.repo)] ?? []) yield decode(raw);
  };
  return { reads, store };
}

const counts = (delivered: Experiment["delivered"]) => ({
  merges: delivered.merges,
  proofs: delivered.proofs,
  unknown: delivered.unknown,
});
const unknownCounts = { merges: null, proofs: null, unknown: null };

describe("the merge facts step, through a recording store", () => {
  test("asks the scoped read once for each experiment repository, for the project, from the cut's first whole hour to its end", async () => {
    const { reads, store } = answering({});
    await refreshed(model(["linux-exp-one", "pine-two", "linux-exp-two"]), store);
    expect(
      reads.map(({ sql, params }) => ({
        objects: [...new Set(sql.match(/\bevents\s*\.\s*\w+/gi))],
        params,
      }))
    ).toEqual(
      ["acme/linux-exp-one", "acme/linux-exp-two"].map((name) => ({
        objects: ["events.experiment_merge_facts_scoped"],
        params: {
          project: "LINUX",
          repo: name,
          since: at("2026-12-24T00:00:00Z"),
          until: at("2026-12-27T06:00:00Z"),
        },
      }))
    );
  });

  test("a covered answer with one matched merge counts it, with its times read from the store's text", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([
      counts(delivered),
      delivered.pulls.map((pull) => [pull.number, pull.mergedAt]),
    ]).toEqual([{ merges: 1, proofs: 1, unknown: 0 }, [[7, "2026-12-25T10:00:00.000Z"]]]);
  });

  test("rows of one answer that name two publications leave the merges unknown", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { version: "v2" })],
    });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("rows of one answer that name two repository IDs leave the merges unknown", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000", { repositoryId: 4002 })],
    });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("its control: rows of one publication and repository ID are counted", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
    });
    expect(counts(await refreshed(model(), store)).merges).toBe(1);
  });

  test("an answer with no coverage row leaves the merges unknown, never 0", async () => {
    const { store } = answering({ [repo]: [mergeRow("m1", 7, "2026-12-25 10:00:00.000")] });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("an empty answer leaves the merges unknown, never 0", async () => {
    expect(counts(await refreshed(model(), answering({}).store))).toEqual(unknownCounts);
  });

  test("two pull requests for one merge commit make that merge unknown", async () => {
    const { store } = answering({
      [repo]: [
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

  test("two merge commits for one pull request make both unknown", async () => {
    const { store } = answering({
      [repo]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m2", 7, "2026-12-25 11:00:00.000"),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual({
      merges: 2,
      proofs: null,
      unknown: 2,
    });
  });

  test("two merge times for one merge make every period unknown", async () => {
    const { store } = answering({
      [repo]: [
        coverage(),
        mergeRow("m1", 7, "2026-12-25 10:00:00.000"),
        mergeRow("m1", 7, "2026-12-25 11:00:00.000"),
      ],
    });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("a missing merge time is filled from a row of the same pull request and merge commit", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", 7, null), mergeRow("m1", 7, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => pull.mergedAt)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["2026-12-25T10:00:00.000Z"],
    ]);
  });

  test("no receipt time stands in for a missing merge time: the merge could fall in any period", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", 7, null, { runAt: "2026-12-25 10:00:00.000" })],
    });
    expect(counts(await refreshed(model(), store))).toEqual(unknownCounts);
  });

  test("a merge with no pull request number is a merge of unknown kind", async () => {
    const { store } = answering({
      [repo]: [coverage(), mergeRow("m1", null, "2026-12-25 10:00:00.000")],
    });
    const delivered = await refreshed(model(), store);
    expect([counts(delivered), delivered.pulls.map((pull) => [pull.number, pull.kind])]).toEqual([
      { merges: 1, proofs: null, unknown: 1 },
      [[null, "unknown"]],
    ]);
  });

  test("a direct push is listed beside the merges, and an unresolved commit touching a proof file leaves the proofs unknown", async () => {
    const commitRow = (sha: string, prState: string) =>
      mergeRow(sha, null, null, {
        kind: "commit",
        prState,
        committedAt: "2026-12-25 12:00:00.000",
      });
    const direct = await refreshed(
      model(),
      answering({ [repo]: [coverage(), commitRow("d1", "direct")] }).store
    );
    const unresolved = await refreshed(
      model(),
      answering({ [repo]: [coverage(), commitRow("u1", "none")] }).store
    );
    expect({
      direct: [counts(direct), direct.commits.map((change) => [change.sha, change.kind])],
      unresolved: [counts(unresolved), unresolved.commits],
    }).toEqual({
      direct: [{ merges: 0, proofs: 0, unknown: 0 }, [["d1", "proof"]]],
      unresolved: [{ merges: 0, proofs: null, unknown: 0 }, []],
    });
  });

  test("a row the step cannot read fails the step, and the section reads unknown with that reason", async () => {
    const { store } = answering({ [repo]: [coverage({ kind: "merge" })] });
    const db = model();
    const delivered = await refreshed(db, store);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("27 Dec, 06:00 UTC");
  });
});

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "merge-facts.test.ts: the stand-in view tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

const standinTables = `
  CREATE TABLE IF NOT EXISTS events.standin_merge_coverage (
    repository_id UInt64, repo String, version String, committed UInt8,
    walk_from_exclusive String, tip_inclusive String,
    covered_from Nullable(Int64), covered_until Nullable(Int64), extended_at Nullable(Int64),
    run_at DateTime64(3, 'UTC'), state LowCardinality(String), reason String
  ) ENGINE = MergeTree ORDER BY (repository_id, version);
  CREATE TABLE IF NOT EXISTS events.standin_merge_proofs (
    repo String, sha String, first_parent String, repository_id Nullable(UInt64),
    pr_state LowCardinality(String), pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')), committed_at Nullable(DateTime64(3, 'UTC')),
    evidence LowCardinality(String),
    files Array(Tuple(old_path String, new_path String, status LowCardinality(String),
      before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8)),
    run_at DateTime64(3, 'UTC'), version String
  ) ENGINE = MergeTree ORDER BY (repo, sha, version);
  CREATE TABLE IF NOT EXISTS events.standin_project_repositories (
    project String, repository_id UInt64, repo String
  ) ENGINE = MergeTree ORDER BY (project, repo)`;

const fileType = `Array(Tuple(old_path String, new_path String, status String,
  before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8))`;
const factTime = "if(f.pr_state = 'matched', f.merged_at, f.committed_at)";
const standinView = `
  CREATE OR REPLACE VIEW events.experiment_merge_facts_scoped AS
  WITH chosen AS (
    SELECT c.repository_id AS repository_id, c.repo AS repo, argMax(c.version, c.run_at) AS version
    FROM events.standin_merge_coverage AS c
    INNER JOIN events.standin_project_repositories AS p
      ON p.repository_id = c.repository_id AND p.repo = c.repo
    WHERE p.project = {project:String} AND c.repo = {repo:String} AND c.committed = 1
    GROUP BY c.repository_id, c.repo
  )
  SELECT 'coverage' AS kind, c.repository_id AS repository_id, c.repo AS repo, c.version AS version,
    c.run_at AS run_at, CAST(c.walk_from_exclusive AS Nullable(String)) AS walk_from_exclusive,
    CAST(c.tip_inclusive AS Nullable(String)) AS tip_inclusive, c.covered_from AS covered_from,
    c.covered_until AS covered_until, c.extended_at AS extended_at,
    CAST(c.state AS Nullable(String)) AS state,
    CAST(nullIf(c.reason, '') AS Nullable(String)) AS reason,
    CAST(NULL AS Nullable(String)) AS sha, CAST(NULL AS Nullable(String)) AS first_parent,
    CAST(NULL AS Nullable(UInt64)) AS pr, CAST(NULL AS Nullable(String)) AS pr_state,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS merged_at,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS committed_at,
    CAST(NULL AS Nullable(String)) AS evidence, CAST([] AS ${fileType}) AS files
  FROM events.standin_merge_coverage AS c
  INNER JOIN chosen ON chosen.repository_id = c.repository_id AND chosen.repo = c.repo
    AND chosen.version = c.version
  UNION ALL
  SELECT if(f.pr_state = 'matched', 'merge', 'commit'), chosen.repository_id, f.repo, f.version,
    f.run_at, CAST(NULL AS Nullable(String)), CAST(NULL AS Nullable(String)),
    CAST(NULL AS Nullable(Int64)), CAST(NULL AS Nullable(Int64)), CAST(NULL AS Nullable(Int64)),
    CAST(NULL AS Nullable(String)), CAST(NULL AS Nullable(String)),
    CAST(f.sha AS Nullable(String)), CAST(f.first_parent AS Nullable(String)),
    if(f.pr_state = 'matched', f.pr, NULL),
    if(f.pr_state = 'matched', NULL, CAST(f.pr_state AS Nullable(String))),
    if(f.pr_state = 'matched', f.merged_at, NULL), if(f.pr_state = 'matched', NULL, f.committed_at),
    CAST(f.evidence AS Nullable(String)), CAST(f.files AS ${fileType})
  FROM events.standin_merge_proofs AS f
  INNER JOIN chosen ON chosen.repo = f.repo AND chosen.version = f.version
  WHERE ${factTime} IS NULL
    OR (toUnixTimestamp64Milli(assumeNotNull(${factTime})) >= {since:Int64}
      AND toUnixTimestamp64Milli(assumeNotNull(${factTime})) < {until:Int64})`;

async function statement(sql: string) {
  const response = await fetch(clickhouse ?? "", { method: "POST", body: sql });
  if (!response.ok) throw new Error(`ClickHouse refused the stand-in: ${await response.text()}`);
}

interface Publication {
  version: string;
  committed: boolean;
  runAt: string;
  state?: string;
  reason?: string;
  coveredFrom?: string;
  coveredUntil?: string;
  merges?: {
    sha: string;
    pr: number | null;
    mergedAt: string | null;
    evidence?: string;
    before?: number;
    after?: number;
  }[];
}

const sqlTime = (isoTime: string) => `'${isoTime.replace("T", " ").replace("Z", "")}'`;

async function published(publications: readonly Publication[], project = "LINUX") {
  for (const table of [
    "events.standin_merge_coverage",
    "events.standin_merge_proofs",
    "events.standin_project_repositories",
  ])
    await statement(`TRUNCATE TABLE ${table}`);
  await statement(
    `INSERT INTO events.standin_project_repositories VALUES ('${project}', 4001, '${repo}')`
  );
  for (const publication of publications) {
    await statement(`INSERT INTO events.standin_merge_coverage VALUES (4001, '${repo}',
      '${publication.version}', ${publication.committed ? 1 : 0}, 'a0', 't-${publication.version}',
      ${at(publication.coveredFrom ?? "2026-12-20T00:00:00Z")},
      ${at(publication.coveredUntil ?? "2026-12-27T05:00:00Z")}, NULL, ${sqlTime(publication.runAt)},
      '${publication.state ?? "complete"}', '${publication.reason ?? ""}')`);
    for (const merge of publication.merges ?? [])
      await statement(`INSERT INTO events.standin_merge_proofs VALUES ('${repo}', '${merge.sha}',
        '${merge.sha}^', 4001, 'matched', ${merge.pr ?? "NULL"},
        ${merge.mergedAt === null ? "NULL" : sqlTime(merge.mergedAt)}, NULL,
        '${merge.evidence ?? "complete"}',
        [('Linux/A/Proof.lean', 'Linux/A/Proof.lean', 'modified', ${merge.before ?? 1}, ${merge.after ?? 0}, 1)],
        ${sqlTime(publication.runAt)}, '${publication.version}')`);
  }
}

const viaStore = () => refreshed(model(), createReader({ TRANSCRIPT_STORE_URL: clickhouse }));

describe.skipIf(!clickhouse)("the merge facts step against a stand-in of the scoped read", () => {
  beforeAll(async () => {
    await statement("CREATE DATABASE IF NOT EXISTS events");
    await statement("CREATE DATABASE IF NOT EXISTS transcripts");
    for (const table of standinTables.split(";")) await statement(table);
    await statement(standinView);
  });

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

  test("no coverage row for the repository and project leaves the merges unknown, never 0", async () => {
    await published(
      [{ version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" }],
      "ANOTHER-PROJECT"
    );
    expect(counts(await viaStore())).toEqual(unknownCounts);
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
