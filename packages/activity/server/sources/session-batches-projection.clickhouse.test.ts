import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { queries } from "./queries";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
// The CI targets (BUILD.bazel bun_test_projection_*) name the server's ClickHouse release.
const release = process.env.ACTIVITY_TEST_CLICKHOUSE_RELEASE;
if (release && !clickhouse)
  throw new Error(`ACTIVITY_TEST_CLICKHOUSE_RELEASE is ${release}, but no ClickHouse URL is set.`);
if (!clickhouse)
  console.warn(
    "session-batches-projection.clickhouse.test.ts: the store tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

// The reads that name sessions take events.session_batches through the store's projection
// by_session, which sorts the table by (host, session_id, batch). A read that ClickHouse plans in
// the table's own order refuses the projection: from 26.12 a DISTINCT does, and the read then takes
// every granule of its hosts.
const database = `activity_batches_${crypto.randomUUID().replaceAll("-", "")}`;
const tables = {
  "events.session_state_sets": `host LowCardinality(String), session_id String, outcome LowCardinality(String),
    cut_loads Int64, cut_inval Int64, epoch UInt32, classifier LowCardinality(String), version UInt64,
    intervals Array(Tuple(state LowCardinality(String), started_at DateTime64(3, 'UTC'),
      ended_at DateTime64(3, 'UTC'), clock LowCardinality(String), counted UInt8))`,
  "events.session_intervals_epochs": "epoch UInt32, classifier String, at DateTime64(3, 'UTC')",
  "events.session_intervals_cuts":
    "taken_at DateTime64(3, 'UTC'), cut_loads Int64, cut_inval Int64",
  "events.session_batches": "host LowCardinality(String), batch Int32, session_id String",
  "events.session_invalidations":
    "at DateTime64(3, 'UTC'), host LowCardinality(String), session_id String",
  "events.issue_sessions": `issue_key String, host LowCardinality(String), session_id String,
    started_at DateTime64(9, 'UTC'), ended_at Nullable(DateTime64(9, 'UTC')), version UInt64, is_deleted UInt8`,
  "transcripts.loads": "host LowCardinality(String), batch Int32, loaded_at DateTime64(3, 'UTC')",
  "transcripts.load_starts":
    "host LowCardinality(String), batch Int32, started_at DateTime64(3, 'UTC')",
  "transcripts.resets": `host LowCardinality(String), batch Int32, session_id String, raw_file String,
    scope LowCardinality(Nullable(String))`,
  "transcripts.sessions": `session_id String, host LowCardinality(String), started_at Nullable(DateTime64(3, 'UTC')),
    ended_at Nullable(DateTime64(3, 'UTC')), batch Int32`,
};
type Table = keyof typeof tables;
// The store's sort keys. session_batches has the store's projection by_session and its
// deduplicate_merge_projection_mode, and small granules, so a few thousand rows give the table many
// granules a host.
const engines: Record<Table, string> = {
  "events.session_state_sets": "ReplacingMergeTree(version) ORDER BY (host, session_id, outcome)",
  "events.session_intervals_epochs": "MergeTree ORDER BY epoch",
  "events.session_intervals_cuts": "MergeTree ORDER BY taken_at",
  "events.session_batches": `ReplacingMergeTree ORDER BY (host, batch, session_id)
    SETTINGS deduplicate_merge_projection_mode = 'rebuild', index_granularity = 64`,
  "events.session_invalidations":
    "MergeTree ORDER BY (host, session_id) SETTINGS enable_block_number_column = 1",
  "events.issue_sessions": "ReplacingMergeTree(version) ORDER BY (issue_key, host, session_id)",
  "transcripts.loads":
    "ReplacingMergeTree ORDER BY (host, batch) SETTINGS enable_block_number_column = 1",
  "transcripts.load_starts": "MergeTree ORDER BY (host, batch)",
  "transcripts.resets": "ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)",
  "transcripts.sessions": "ReplacingMergeTree ORDER BY (session_id, host)",
};
const projection =
  "ALTER TABLE events.session_batches ADD PROJECTION by_session (SELECT host, session_id, batch ORDER BY (host, session_id, batch))";

function local(sql: string) {
  const named = sql.replace(/\b(?:events|transcripts)\.([a-z_]+)\b/g, (name, table: string) =>
    name in tables ? `${database}.${table}` : name
  );
  if (/\b(?:events|transcripts)\./.test(named)) throw new Error("A store table has no local name.");
  return named;
}

type Value = number | string | readonly string[];
async function send(
  sql: string,
  params: Record<string, Value> = {},
  settings: Record<string, string> = {}
) {
  const url = new URL(clickhouse ?? "");
  for (const [name, value] of Object.entries(params))
    url.searchParams.set(
      `param_${name}`,
      typeof value === "object" ? `[${value.map((item) => `'${item}'`).join(",")}]` : String(value)
    );
  for (const [name, value] of Object.entries(settings)) url.searchParams.set(name, value);
  const response = await fetch(url, {
    method: "POST",
    body: local(sql),
    signal: AbortSignal.timeout(20_000),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`ClickHouse refused the statement: ${text}`);
  return text;
}

const minute = 60_000;
const at = 1_900_000_020_000;
const window = { from: at, to: at + 60 * minute, observedAt: at + 61 * minute };
const host = "fixture-host";
const sessionId = "fixture-session";
const time = (ms: number) => `fromUnixTimestamp64Milli(${ms}, 'UTC')`;
// 3,000 other sessions of the same host, in batches of 20, so the table's order by batch spreads
// the host over every granule and the projection holds the named session in one. The rows go in
// one insert: with a second part, 26.8 and 26.12 both read the table for this fixture.
const others = 3_000;
const rows: Record<Table, readonly string[]> = {
  "events.session_state_sets": [
    `VALUES ('${host}', '${sessionId}', 'ok', 50, 0, 7, 'fixture', 9,
      [('model', ${time(at + 10 * minute)}, ${time(at + 20 * minute)}, 'whole', 1)])`,
  ],
  "events.session_intervals_epochs": [`VALUES (7, 'fixture', ${time(at - 10 * minute)})`],
  "events.session_intervals_cuts": [`VALUES (${time(at + 30 * minute)}, 100, 100)`],
  "events.session_batches": [
    `SELECT '${host}', toInt32(if(number = 0, 1, 1 + intDiv(number, 20))),
      if(number = 0, '${sessionId}', concat('other-', leftPad(toString(number), 5, '0')))
      FROM numbers(${others + 1})`,
  ],
  "events.session_invalidations": [],
  "events.issue_sessions": [
    `VALUES ('DEMO-1', '${host}', '${sessionId}', ${time(at + 5 * minute)}, ${time(at + 50 * minute)}, 1, 0)`,
  ],
  "transcripts.loads": [`VALUES ('${host}', 1, ${time(at + 30 * minute)})`],
  "transcripts.load_starts": [],
  "transcripts.resets": [],
  "transcripts.sessions": [
    `VALUES ('${sessionId}', '${host}', ${time(at + 5 * minute)}, ${time(at + 50 * minute)}, 1)`,
  ],
};

const named = { hosts: [host], sessions: [sessionId] };
const revision = { host, sessionId, revision: "9" };
const reads = [
  [
    "selectedIntervalRevisions",
    queries.selectedIntervalRevisions,
    named,
    [{ ...revision, certified: 1, refused: 0 }],
  ],
  [
    "memberRangeIntervalRevisions",
    queries.memberRangeIntervalRevisions,
    { lowHost: host, lowSession: sessionId, highHost: host, highSession: sessionId, issueKeys: [] },
    [{ ...revision, certified: 1, refused: 0 }],
  ],
  [
    "recoverableWork",
    queries.recoverableWork,
    { ...named, revisions: [""] },
    [
      {
        host,
        sessionId,
        from: at + 10 * minute,
        to: at + 20 * minute,
        state: "model",
        classifier: "fixture",
        revision: "9",
        classifiedFrom: at + 10 * minute,
        classifiedTo: at + 20 * minute,
        completeThrough: at + 30 * minute,
      },
    ],
  ],
  [
    "recoverableWorkProofs",
    queries.recoverableWorkProofs,
    { ...named, revisions: [""] },
    [{ ...revision, completeThrough: at + 30 * minute }],
  ],
] as const;

async function answer(
  sql: string,
  params: Record<string, Value>,
  settings: Record<string, string>
) {
  const body = await send(`${sql} FORMAT JSONEachRow`, params, {
    output_format_json_quote_64bit_integers: "0",
    ...settings,
  });
  return body
    .split("\n")
    .filter((line) => line.trim())
    .map((line) => JSON.parse(line));
}

/**
 * A read's rows, with the projections the server's query log says it used and the rows it read.
 * The log covers the reads inside a subquery that builds an IN set, which EXPLAIN does not expand.
 * ClickHouse finishes an HTTP answer before it adds the read's QueryFinish row to its log, and it
 * takes the read out of system.processes only after that row is added. So the log is flushed once
 * the read has left system.processes, and then holds its row.
 */
async function logged(
  sql: string,
  params: Record<string, Value>,
  settings: Record<string, string> = {}
) {
  const id = `activity-batches-${crypto.randomUUID()}`;
  const rows = await answer(sql, params, { ...settings, query_id: id });
  while (
    (await send(`SELECT count() FROM system.processes WHERE query_id = '${id}'`)).trim() !== "0"
  ) {
    // Each turn asks the server again; the read leaves its process list just after it answers.
  }
  await send("SYSTEM FLUSH LOGS");
  const [entry] = (
    await send(
      `SELECT projections, read_rows FROM system.query_log WHERE type = 'QueryFinish' AND query_id = '${id}' FORMAT JSONEachRow`,
      {},
      { output_format_json_quote_64bit_integers: "0" }
    )
  )
    .split("\n")
    .filter((line) => line.trim())
    .map((line) => JSON.parse(line) as { projections: string[]; read_rows: number });
  if (entry === undefined) throw new Error(`The query log has no finished query ${id}.`);
  return { rows, projections: entry.projections, readRows: entry.read_rows };
}

let created = false;
async function prepareStore() {
  if (release) {
    const version = (await send("SELECT version()")).trim();
    if (version !== release)
      throw new Error(`The store runs ClickHouse ${version}, not ${release}.`);
  }
  await send(`CREATE DATABASE ${database}`);
  created = true;
  for (const [table, columns] of Object.entries(tables))
    await send(`CREATE TABLE ${table} (${columns}) ENGINE = ${engines[table as Table]}`);
  await send(projection);
  for (const [table, values] of Object.entries(rows))
    for (const value of values) await send(`INSERT INTO ${table} ${value}`);
}

describe.skipIf(!clickhouse)("the reads that name sessions, on a store", () => {
  let setup: Promise<void> | undefined;
  beforeAll(() => {
    setup = prepareStore();
    return setup;
  });
  afterAll(async () => {
    await setup?.catch(() => {});
    if (created) await send(`DROP DATABASE ${database}`);
  });

  test.each(reads)(
    "%s reads events.session_batches through by_session, with the rows it reads from the table",
    async (_, sql, keys, expected) => {
      const params = { ...window, ...keys };
      const projected = await logged(sql, params);
      // The control: without projections, the same read takes the host's rows from the table.
      const table = await logged(sql, params, { optimize_use_projections: "0" });
      expect(projected.rows).toEqual([...expected]);
      expect(table.rows).toEqual(projected.rows);
      expect(projected.projections).toEqual([`${database}.session_batches.by_session`]);
      expect(table.projections).toEqual([]);
      expect(table.readRows - projected.readRows).toBeGreaterThan(others / 2);
    }
  );
});
