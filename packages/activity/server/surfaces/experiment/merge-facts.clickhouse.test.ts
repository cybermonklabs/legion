import { beforeAll, describe, expect, test } from "bun:test";
import { createReader } from "../../sources/store";
import { readGraded } from "./graded";
import {
  at,
  counts,
  type cut,
  experiment,
  from,
  longCut,
  model,
  numbers,
  project,
  proofFile,
  refreshed,
  repo,
  runKey,
  to,
  unknownCounts,
} from "./merge-facts.fixture";
import { readMerges } from "./merges";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "merge-facts.clickhouse.test.ts: the stand-in view tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

const fileType = `Array(Tuple(old_path String, new_path String, status String,
  before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8,
  declarations Array(Tuple(side String, kind String, name Nullable(String), count UInt32)),
  reason LowCardinality(String)))`;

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
    files ${fileType},
    run_at DateTime64(3, 'UTC'), version String
  ) ENGINE = MergeTree ORDER BY (run_key, sha, version)`;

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
  files?: "empty" | "without_declarations";
  before?: number;
  after?: number;
  fileReason?: string;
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
    for (const merge of publication.merges ?? []) {
      const before = merge.before ?? 1;
      const after = merge.fileReason ? "NULL" : (merge.after ?? 0);
      const declarations =
        merge.files === "without_declarations" || merge.fileReason
          ? "[]"
          : `[('before', 'theorem', 'Kernel.sched', ${before}),
              ('after', 'theorem', 'Kernel.sched', ${after})]`;
      const files =
        merge.files === "empty"
          ? "[]"
          : `[('${proofFile.old_path}', '${proofFile.new_path}', 'modified', ${before}, ${after},
              ${merge.fileReason ? 0 : 1}, ${declarations}, '${merge.fileReason ?? ""}')]`;
      await statement(`INSERT INTO events.standin_merge_proofs VALUES ('${key}', ${repositoryId},
        '${repo}', '1', '${merge.sha}', '${merge.sha}^', 'matched', ${merge.pr ?? "NULL"},
        ${merge.mergedAt === null ? "NULL" : sqlTime(merge.mergedAt)}, NULL,
        '${merge.evidence ?? "declarations_complete"}',
        ${files},
        ${sqlTime(publication.runAt)}, '${publication.version}')`);
    }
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

  test("ClickHouse distinguishes an empty v5 declaration list from v4 evidence", async () => {
    const publication = {
      version: "v1",
      committed: true,
      runAt: "2026-12-27T03:00:00Z",
      merges: [
        {
          sha: "v4",
          pr: 7,
          mergedAt: "2026-12-25T10:00:00Z",
          evidence: "complete",
          files: "without_declarations",
        },
        {
          sha: "v5",
          pr: 8,
          mergedAt: "2026-12-25T11:00:00Z",
          evidence: "declarations_complete",
          files: "without_declarations",
        },
        {
          sha: "old-none",
          pr: 9,
          mergedAt: "2026-12-25T12:00:00Z",
          evidence: "no_proof_path",
          files: "empty",
        },
        { sha: "other-format", pr: 10, mergedAt: "2026-12-25T13:00:00Z", evidence: "disagree" },
        {
          sha: "v5-none",
          pr: 11,
          mergedAt: "2026-12-25T14:00:00Z",
          evidence: "no_lean_or_rocq_file",
          files: "empty",
        },
      ],
    } satisfies Publication;
    await published([publication]);
    const delivered = await viaStore();
    expect([counts(delivered), delivered.pulls.map(({ sha, kind }) => [sha, kind])]).toEqual([
      { merges: 5, proofs: null, unknown: 3 },
      [
        ["v4", "unknown"],
        ["v5", "other"],
        ["old-none", "unknown"],
        ["other-format", "unknown"],
        ["v5-none", "other"],
      ],
    ]);

    await published([
      {
        ...publication,
        merges: publication.merges.map((merge) =>
          merge.evidence === "declarations_complete" || merge.evidence === "no_lean_or_rocq_file"
            ? merge
            : { ...merge, evidence: "declarations_incomplete", files: "empty" }
        ),
      },
    ]);
    const incomplete = await viaStore();
    expect(counts(incomplete)).toEqual(counts(delivered));
    expect(delivered.reason).toMatch(/\b3\b/);
    expect(incomplete.reason).toMatch(/\b3\b/);
    expect(delivered.reason).not.toBe(incomplete.reason);
  });

  test("a changed file reason survives refresh and does not affect its merge verdict", async () => {
    const firstReason = "unsupported_lean_header";
    const secondReason = "rocq_not_read";
    const db = model();
    const merge: StandinMerge = {
      sha: "unreadable",
      pr: 7,
      mergedAt: "2026-12-25T10:00:00Z",
      evidence: "declarations_incomplete",
      files: "without_declarations",
    };
    const publication = {
      version: "v1",
      committed: true,
      runAt: "2026-12-27T03:00:00Z",
    };
    await published([{ ...publication, merges: [{ ...merge, fileReason: firstReason }] }]);
    const first = await viaStore(db);
    await published([
      {
        ...publication,
        merges: [
          { ...merge, fileReason: secondReason },
          { ...merge, fileReason: firstReason },
        ],
      },
    ]);
    const repeated = await viaStore(db);
    await published([{ ...publication, merges: [{ ...merge, fileReason: secondReason }] }]);
    const updated = await viaStore(db);
    const [original] = first.pulls;
    const [afterRepeat] = repeated.pulls;
    const [afterUpdate] = updated.pulls;
    expect(original?.kind).toBe("unknown");
    expect(afterRepeat?.kind).toBe(original?.kind);
    expect(afterUpdate?.kind).toBe(original?.kind);
    expect(repeated.reason).toBe(first.reason);
    expect(afterRepeat?.changedPaths?.map(({ path }) => path)).toEqual([proofFile.new_path]);
    expect(original?.changedPaths).toEqual([{ path: proofFile.new_path, reason: firstReason }]);
    expect(afterUpdate?.changedPaths).toEqual([{ path: proofFile.new_path, reason: secondReason }]);
    expect(counts(repeated)).toEqual(counts(first));
    expect(counts(updated)).toEqual(counts(first));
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
        merges: [
          {
            sha: "m1",
            pr: 7,
            mergedAt: "2026-12-25T10:00:00Z",
            evidence: "declarations_incomplete",
          },
        ],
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
