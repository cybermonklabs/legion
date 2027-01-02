import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { iso } from "../../selection";
import { createReader, type StoreReader, StoreResponseError } from "../../sources/store";
import type { Experiment } from "./contract";
import { migrations, routes } from "./index";
import { mergeFactsSql } from "./merge-facts";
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
  refreshed,
  repo,
  runKey,
  to,
  unknownCounts,
} from "./merge-facts.fixture";
import { withSettings } from "./settings.fixture";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "merge-facts.clickhouse.test.ts: the stand-in view tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

const fileType = `Array(Tuple(old_path String, new_path String, status String,
  before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8,
  declarations Array(Tuple(side String, kind String, name String, count UInt32)), reason String))`;

const standinTables = (objects: Objects) => `
  CREATE TABLE ${objects.launches} (
    project String, experiment_id String, run_key String, measure String
  ) ENGINE = Memory;
  CREATE TABLE ${objects.coverage} (
    run_key String, repository_id UInt64, repo String, registration_version String,
    version String, committed UInt8,
    covered_from Nullable(DateTime64(3, 'UTC')), covered_until Nullable(DateTime64(3, 'UTC')),
    extended_at Nullable(DateTime64(3, 'UTC')), run_at DateTime64(3, 'UTC'),
    state LowCardinality(String), reason String
  ) ENGINE = Memory;
  CREATE TABLE ${objects.proofs} (
    run_key String, repository_id UInt64, repo String, registration_version String,
    sha String, first_parent String, pr_state LowCardinality(String), pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')), committed_at Nullable(DateTime64(3, 'UTC')),
    evidence LowCardinality(String),
    files ${fileType},
    run_at DateTime64(3, 'UTC'), version String
  ) ENGINE = Memory`;

const factTime = "if(f.pr_state = 'matched', f.merged_at, f.committed_at)";
const standinView = (objects: Objects) => `
  CREATE VIEW ${objects.view} AS
  WITH launch AS (
    SELECT project, experiment_id, run_key, measure FROM ${objects.launches}
    WHERE project = {project:String} AND experiment_id = {experiment_id:String}
  ),
  chosen AS (
    SELECT c.run_key AS run_key, argMax(c.version, c.run_at) AS version
    FROM ${objects.coverage} AS c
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
  FROM ${objects.coverage} AS c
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
  FROM ${objects.proofs} AS f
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

interface Objects {
  launches: string;
  coverage: string;
  proofs: string;
  view: string;
}

interface Standin extends Objects {
  store: StoreReader;
}

const sqlTime = (isoTime: string) => `'${isoTime.replace("T", " ").replace("Z", "")}'`;
const productionView = "events.experiment_merge_facts_scoped(";
const run = `merge_facts_standin_${crypto.randomUUID().replaceAll("-", "")}`;
const setups: Promise<void>[] = [];
let created = false;
let made = 0;

function readerOf(view: string): StoreReader {
  const read = createReader({ TRANSCRIPT_STORE_URL: clickhouse });
  return (sql, params, decode, signal, executionSeconds, queryId) => {
    const parts = sql.split(productionView);
    if (sql !== mergeFactsSql || parts.length !== 2)
      throw new Error(
        `The stand-in answers only the merge facts statement, which names ${productionView} once.`
      );
    return read(parts.join(`${view}(`), params, decode, signal, executionSeconds, queryId);
  };
}

// Each statement is one request, and under load a case's time is mostly the requests it waits for
// in turn. So the tables are made at once, and then the view and every table's rows at once: two
// waits for a stand-in, whatever it holds.
async function standUp(
  objects: Objects,
  publications: readonly Publication[],
  launches: readonly Launch[]
) {
  await Promise.all(standinTables(objects).split(";").map(statement));
  await Promise.all([statement(standinView(objects)), insert(objects, publications, launches)]);
}

/** Writes the rows of the publications and launches into a stand-in's tables, one request each. */
async function insert(
  objects: Objects,
  publications: readonly Publication[],
  launches: readonly Launch[]
) {
  const launchRows = launches.map(
    (launch) => `('${launch.project ?? project}', '${launch.experimentId ?? experiment}',
      '${launch.runKey ?? runKey}', 'proofs')`
  );
  const coverageRows = publications.map(
    (publication) => `('${publication.runKey ?? runKey}', ${publication.repositoryId ?? 4001},
      '${repo}', '1', '${publication.version}', ${publication.committed ? 1 : 0},
      ${sqlTime(publication.coveredFrom ?? "2026-12-19T00:00:00Z")},
      ${sqlTime(publication.coveredUntil ?? "2026-12-27T06:00:00Z")}, NULL,
      ${sqlTime(publication.runAt)}, '${publication.state ?? "complete"}',
      '${publication.reason ?? ""}')`
  );
  const proofRows = publications.flatMap((publication) =>
    (publication.merges ?? []).map((merge) => {
      const before = merge.before ?? 1;
      const after = merge.after ?? 0;
      const complete = merge.fileReason === undefined;
      const declarations = complete
        ? `[('before', 'theorem', 'Sample.proof', ${before}), ('after', 'theorem', 'Sample.proof', ${after})]`
        : "[]";
      return `('${publication.runKey ?? runKey}', ${publication.repositoryId ?? 4001},
        '${repo}', '1', '${merge.sha}', '${merge.sha}^', 'matched', ${merge.pr ?? "NULL"},
        ${merge.mergedAt === null ? "NULL" : sqlTime(merge.mergedAt)}, NULL,
        '${merge.evidence ?? "declarations_complete"}',
        [('Linux/A/Proof.lean', 'Linux/A/Proof.lean', 'modified', ${complete ? before : "NULL"},
          ${complete ? after : "NULL"}, ${complete ? 1 : 0}, ${declarations}, '${merge.fileReason ?? ""}')],
        ${sqlTime(publication.runAt)}, '${publication.version}')`;
    })
  );
  const inserts: [string, string[]][] = [
    [objects.launches, launchRows],
    [objects.coverage, coverageRows],
    [objects.proofs, proofRows],
  ];
  await Promise.all(
    inserts
      .filter(([, rows]) => rows.length > 0)
      .map(([table, rows]) => statement(`INSERT INTO ${table} VALUES ${rows.join(",\n")}`))
  );
}

async function published(
  publications: readonly Publication[],
  launches: readonly Launch[] = [{}]
): Promise<Standin> {
  made += 1;
  const objects = {
    launches: `${run}.launches_${made}`,
    coverage: `${run}.merge_coverage_${made}`,
    proofs: `${run}.merge_proofs_${made}`,
    view: `${run}.experiment_merge_facts_scoped_${made}`,
  };
  const setup = standUp(objects, publications, launches);
  setups.push(setup);
  await setup;
  return { ...objects, store: readerOf(objects.view) };
}

/** Publishes more into a stand-in, as a later run of the pipeline does. */
async function republished(standin: Standin, publications: readonly Publication[]) {
  const setup = insert(standin, publications, []);
  setups.push(setup);
  await setup;
}

const viaStore = (
  standin: Standin,
  db = model(),
  options: { scope?: readonly string[]; over?: typeof cut } = {}
) => refreshed(db, standin.store, options);

describe.skipIf(!clickhouse)("the merge facts step against a stand-in of the scoped read", () => {
  beforeAll(async () => {
    await statement("CREATE DATABASE IF NOT EXISTS transcripts");
    const creation = statement(`CREATE DATABASE ${run} ENGINE = Memory`).then(() => {
      created = true;
    });
    setups.push(creation);
    await creation;
  });

  afterAll(async () => {
    await Promise.allSettled(setups);
    if (created) await statement(`DROP DATABASE ${run}`);
  });

  test("of several committed publications, the latest whole one gives the merge's files, not an earlier one", async () => {
    const standin = await published([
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
    const delivered = await viaStore(standin);
    expect([counts(delivered), delivered.pulls.map((pull) => pull.kind)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["proof"],
    ]);
  });

  test("a changed file reason survives refresh and does not affect its merge verdict", async () => {
    using db = model();
    const merge: StandinMerge = {
      sha: "unreadable",
      pr: 7,
      mergedAt: "2026-12-25T10:00:00Z",
      evidence: "declarations_incomplete",
    };
    const first = { ...merge, fileReason: "unsupported_lean_header" };
    const second = { ...merge, fileReason: "rocq_not_read" };
    // One stand-in takes each later publication, as the pipeline's later runs add theirs; the
    // latest whole one gives the merge's files (the case above).
    const standin = await published([
      { version: "v1", runAt: "2026-12-27T01:00:00Z", committed: true, merges: [first] },
    ]);
    const initial = await viaStore(standin, db);
    await republished(standin, [
      { version: "v2", runAt: "2026-12-27T02:00:00Z", committed: true, merges: [second, first] },
    ]);
    const repeated = await viaStore(standin, db);
    await republished(standin, [
      { version: "v3", runAt: "2026-12-27T03:00:00Z", committed: true, merges: [second] },
    ]);
    const updated = await viaStore(standin, db);
    for (const result of [initial, repeated, updated]) {
      expect(counts(result)).toEqual({ merges: 1, proofs: null, unknown: 1 });
      expect(result.pulls.map(({ kind }) => kind)).toEqual(["unknown"]);
      expect(result.reason).toBe(initial.reason);
    }
    expect(initial.pulls[0]?.changedPaths).toEqual([
      { path: "Linux/A/Proof.lean", reason: "unsupported_lean_header" },
    ]);
    expect(repeated.pulls[0]?.changedPaths?.map(({ path }) => path)).toEqual([
      "Linux/A/Proof.lean",
    ]);
    expect(updated.pulls[0]?.changedPaths).toEqual([
      { path: "Linux/A/Proof.lean", reason: "rocq_not_read" },
    ]);
  });

  test("a newer incomplete publication does not hide a gap", async () => {
    const standin = await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        coveredUntil: "2026-12-26T00:00:00Z",
      },
      { version: "v2", committed: false, runAt: "2026-12-27T03:00:00Z" },
    ]);
    const delivered = await viaStore(standin);
    expect([counts(delivered), delivered.repositories]).toEqual([
      unknownCounts,
      [{ repo, repositoryId: 4001, runKey }],
    ]);
  });

  test("a newer incomplete publication does not count its partial result", async () => {
    const standin = await published([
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
    expect(counts(await viaStore(standin))).toEqual({ merges: 1, proofs: 1, unknown: 0 });
  });

  test("no project binding leaves the experiment's merges and repositories unknown", async () => {
    const publication = { version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" };
    const unbound = await published([publication], [{ project: "ANOTHER-PROJECT" }]);
    const partial = await published([
      { ...publication, state: "partial", reason: "a late close reopened an earlier segment" },
    ]);
    const delivered = await viaStore(unbound);
    const control = await viaStore(partial);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.repositories).toEqual([]);
    expect(delivered.reason).toContain(experiment);
    expect(counts(control)).toEqual(unknownCounts);
    expect(control.reason).toContain("a late close reopened an earlier segment");
    expect(delivered.reason).not.toBe(control.reason);
  });

  test("a state other than complete leaves the merges unknown, with the coverage row's reason", async () => {
    const standin = await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        state: "partial",
        reason: "a late close reopened an earlier segment",
      },
    ]);
    const delivered = await viaStore(standin);
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(delivered.reason).toContain("a late close reopened an earlier segment");
  });

  test("covered_until before the period's end leaves the merges unknown", async () => {
    const standin = await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        coveredUntil: "2026-12-26T23:00:00Z",
      },
    ]);
    const delivered = await viaStore(standin);
    expect([counts(delivered), delivered.repositories]).toEqual([
      unknownCounts,
      [{ repo, repositoryId: 4001, runKey }],
    ]);
  });

  test("its control: a complete publication that covers the window with no merge reads 0", async () => {
    const standin = await published([
      { version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" },
    ]);
    expect(counts(await viaStore(standin))).toEqual({ merges: 0, proofs: 0, unknown: 0 });
  });

  test("a merge with incomplete evidence is a merge of unknown kind", async () => {
    const standin = await published([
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
    expect(counts(await viaStore(standin))).toEqual({ merges: 1, proofs: null, unknown: 1 });
  });

  test("a merge with no pull request number is a merge of unknown kind", async () => {
    const standin = await published([
      {
        version: "v1",
        committed: true,
        runAt: "2026-12-27T01:00:00Z",
        merges: [{ sha: "m1", pr: null, mergedAt: "2026-12-25T10:00:00Z" }],
      },
    ]);
    expect(counts(await viaStore(standin))).toEqual({ merges: 1, proofs: null, unknown: 1 });
  });

  test("one launch whose experiment ID and run key differ: its merges count under the experiment, with the run key for audit", async () => {
    const standin = await published(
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
    const delivered = await viaStore(standin, model(["pine-two"]), { scope: ["pine-two"] });
    expect([counts(delivered), delivered.pulls.map((pull) => pull.runKey)]).toEqual([
      { merges: 1, proofs: 1, unknown: 0 },
      ["pt-launch-7"],
    ]);
  });

  test("two launches of one repository, each with its own experiment ID: each scope alone shows only its own merge, and its grades read unknown", async () => {
    const standin = await published(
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
    const readModel = openModel(":memory:", migrations);
    readModel.db.run(
      `UPDATE generation SET id = 'g1', start_at = ?1, end_at = ?2, observed_at = ?2,
        published_at = ?2, session_spans_generation_id = 'g1', work_sums_generation_id = 'g1',
        uncounted_work_generation_id = 'g1'`,
      [from, to]
    );
    await viaStore(standin, model(["study-a", "study-b"], readModel.db), { scope: [] });
    const alone = (id: string) =>
      withSettings(
        { ACTIVITY_EXPERIMENT_PROJECT: project, ACTIVITY_EXPERIMENT_REPOSITORY_OWNER: "acme" },
        async () => {
          const [route] = routes({ model: readModel, store: standin.store });
          if (!route) throw new Error("the Experiment surface has no route");
          const page = (await route.handle({
            selection: {
              scope: { kind: "experiments", ids: [id] },
              window: { from: iso(from), to: iso(to) },
            },
            signal: new AbortController().signal,
          } as Parameters<typeof route.handle>[0])) as Experiment;
          return {
            pulls: numbers(page.delivered),
            grades: { functions: page.graded.functionsAdded, points: page.graded.pointsAdded },
          };
        }
      );
    expect([await alone("study-a"), await alone("study-b")]).toEqual([
      { pulls: [1], grades: { functions: null, points: null } },
      { pulls: [2], grades: { functions: null, points: null } },
    ]);
  });

  test("each piece of a long period is asked with its own UTC bounds, holds only its own merges, and a window across both counts each once", async () => {
    const standin = await published([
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
    const delivered = await viaStore(standin, db, { over: longCut });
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

  test("dropping the scoped merge view makes delivery unknown with the store's refusal code and time", async () => {
    const standin = await published([
      { version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" },
    ]);
    const before = counts(await viaStore(standin));
    await statement(`DROP VIEW ${standin.view}`);
    const codes = new Set<number>();
    const store: StoreReader = async function* (sql, params, decode, signal, seconds, queryId) {
      try {
        yield* standin.store(sql, params, decode, signal, seconds, queryId);
      } catch (error) {
        if (error instanceof StoreResponseError && error.clickHouseCode !== undefined)
          codes.add(error.clickHouseCode);
        throw error;
      }
    };
    const delivered = await viaStore({ ...standin, store });
    expect(before).toEqual({ merges: 0, proofs: 0, unknown: 0 });
    expect(counts(delivered)).toEqual(unknownCounts);
    expect(codes.size).toBe(1);
    const [code] = codes;
    expect(delivered.reason).toMatch(new RegExp(`\\b${code}\\b`));
    expect(delivered.reason).toContain("27 Dec, 06:00 UTC");
  });

  test("two stand-ins on one server each read only their own publication, whatever the other writes or drops", async () => {
    const [quiet, busy] = await Promise.all([
      published([{ version: "v1", committed: true, runAt: "2026-12-27T01:00:00Z" }]),
      published([
        {
          version: "v1",
          committed: true,
          runAt: "2026-12-27T01:00:00Z",
          merges: [{ sha: "m1", pr: 7, mergedAt: "2026-12-25T10:00:00Z" }],
        },
      ]),
    ]);
    const [quietRead, busyRead] = await Promise.all([viaStore(quiet), viaStore(busy)]);
    const names = (standin: Standin) => [
      standin.view,
      standin.launches,
      standin.coverage,
      standin.proofs,
    ];
    for (const object of names(busy)) await statement(`DROP TABLE ${object}`);
    const quietAfterDrop = await viaStore(quiet);
    expect({
      shared: names(quiet).filter((name) => names(busy).includes(name)),
      quiet: counts(quietRead),
      busy: counts(busyRead),
      quietAfterDrop: counts(quietAfterDrop),
    }).toEqual({
      shared: [],
      quiet: { merges: 0, proofs: 0, unknown: 0 },
      busy: { merges: 1, proofs: 1, unknown: 0 },
      quietAfterDrop: { merges: 0, proofs: 0, unknown: 0 },
    });
  });
});
