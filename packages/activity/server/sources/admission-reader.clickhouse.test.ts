import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createReader } from "./store";
import { admissionThreads, timeSplitSql } from "./time-split-reads";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "admission-reader.clickhouse.test.ts: the store tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL whose default user may create users and roles (a writable user directory), such as http://127.0.0.1:8123/, to run them."
  );

const id = crypto.randomUUID().replaceAll("-", "");
const database = `activity_admission_${id}`;
const role = `activity_reader_${id}`;
const user = `activity_read_${id}`;
const password = crypto.randomUUID();

function local(sql: string) {
  const named = sql.replaceAll(
    "events.legion_state_events_public",
    `${database}.legion_state_events_public`
  );
  if (/\b(?:transcripts|events)\./.test(named)) throw new Error("A store table has no local name.");
  return named;
}

async function statement(sql: string) {
  const response = await fetch(clickhouse ?? "", {
    method: "POST",
    body: sql,
    signal: AbortSignal.timeout(30_000),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`ClickHouse refused a statement: ${text}`);
  return text;
}

const hour = 3_600_000;
const start = Date.UTC(2030, 4, 6);
const since = start + 4 * hour;
const window = { fromNs: BigInt(since) * 1_000_000n, toNs: BigInt(start + 8 * hour) * 1_000_000n };
const snapshot = (project: string, issue: string, at: number, seq: number, waiting: string[]) =>
  `('d','${project}','s','r',${seq},${seq},${seq},fromUnixTimestamp64Milli(${at}, 'UTC'),0,'admission','${issue}','${JSON.stringify({ admission: { waiting } })}','${project}',fromUnixTimestamp64Milli(${at}, 'UTC'))`;

/**
 * The store's reader role as the telemetry migrations leave it (`20261222131609`,
 * `20261230150000`): read-only, with five settings a query may change. A user of it is given
 * Activity's statement through Activity's own reader, with every setting that reader sends.
 */
async function prepareStore() {
  await statement("CREATE DATABASE IF NOT EXISTS transcripts");
  await statement(`CREATE DATABASE ${database}`);
  await statement(`CREATE TABLE ${database}.legion_state_events (
    deployment LowCardinality(String), project LowCardinality(String), state_id String, run String,
    seq UInt64, first_seq UInt64, last_seq UInt64, at DateTime64(3, 'UTC'), more UInt8,
    kind LowCardinality(String), issue_key String, event String, project_key String,
    written_at DateTime64(3, 'UTC')
  ) ENGINE = ReplacingMergeTree ORDER BY (project, issue_key, deployment, state_id, run, seq)`);
  await statement(
    `CREATE TABLE ${database}.public_projects (project_key String) ENGINE = MergeTree ORDER BY project_key`
  );
  await statement(`INSERT INTO ${database}.public_projects VALUES ('EXA')`);
  await statement(`CREATE VIEW ${database}.legion_state_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM ${database}.legion_state_events
PREWHERE project_key = '' OR project_key IN (SELECT project_key FROM ${database}.public_projects)`);
  await statement(
    `INSERT INTO ${database}.legion_state_events VALUES ${[
      snapshot("EXA", "", start + hour, 1, []),
      snapshot("EXA", "", start + 2 * hour, 2, ["EXA-1"]),
      snapshot("EXA", "", start + 5 * hour, 3, ["EXA-2"]),
      snapshot("EXA", "EXA-9", start + 6 * hour, 4, ["EXA-9"]),
      snapshot("PRIV", "", start + 2 * hour, 1, ["PRIV-1"]),
      snapshot("PRIV", "", start + 5 * hour, 2, ["PRIV-2"]),
    ].join(", ")}`
  );
  await statement(
    `CREATE ROLE ${role} SETTINGS query_plan_join_swap_table = 0, use_query_condition_cache = 0`
  );
  await statement(`ALTER ROLE ${role} MODIFY SETTINGS readonly = 1,
    log_comment CHANGEABLE_IN_READONLY, max_execution_time CHANGEABLE_IN_READONLY,
    max_memory_usage CHANGEABLE_IN_READONLY, max_threads CHANGEABLE_IN_READONLY,
    output_format_json_quote_64bit_integers CHANGEABLE_IN_READONLY`);
  await statement(`GRANT SELECT ON ${database}.legion_state_events_public TO ${role}`);
  await statement(
    `CREATE USER ${user} IDENTIFIED BY '${password}' HOST LOCAL DEFAULT ROLE ${role}`
  );
  await statement(`GRANT ${role} TO ${user}`);
}

type Row = { at_ms: number; seq: number; prior: number; waiting: string[] };
const decode = (raw: unknown): Row => {
  const row = raw as {
    at_ms: string | number;
    seq: string | number;
    prior: number;
    waiting: string[];
  };
  return { at_ms: Number(row.at_ms), seq: Number(row.seq), prior: row.prior, waiting: row.waiting };
};
const asReader = (extra = "") => {
  const url = new URL(clickhouse ?? "http://127.0.0.1:1/");
  url.searchParams.set("user", user);
  url.searchParams.set("password", password);
  const read = createReader({ TRANSCRIPT_STORE_URL: `${url.href}${extra}` });
  return async (project: string, queryId?: string) =>
    (
      await Array.fromAsync(
        read(
          local(timeSplitSql.admission(project, since, window)),
          {},
          decode,
          AbortSignal.timeout(30_000),
          60,
          queryId,
          admissionThreads
        )
      )
    ).sort((a, b) => a.prior - b.prior || a.at_ms - b.at_ms);
};

describe.skipIf(!clickhouse)("the admission read as a user of the store's reader role", () => {
  beforeAll(prepareStore, 60_000);
  afterAll(async () => {
    await statement(`DROP USER IF EXISTS ${user}`);
    await statement(`DROP ROLE IF EXISTS ${role}`);
    await statement(`DROP DATABASE IF EXISTS ${database}`);
  });

  test("the role accepts the statement and every setting Activity's reader sends", async () => {
    expect(await asReader()("EXA")).toEqual([
      { at_ms: start + 5 * hour, seq: 3, prior: 0, waiting: ["EXA-2"] },
      { at_ms: start + 2 * hour, seq: 2, prior: 1, waiting: ["EXA-1"] },
      { at_ms: start + 6 * hour, seq: 4, prior: 2, waiting: [] },
    ]);
  });

  test("the admission read runs with Activity's thread count, which the role lets it set", async () => {
    const queryId = `admission-${crypto.randomUUID()}`;
    await asReader()("EXA", queryId);
    await statement("SYSTEM FLUSH LOGS");
    // The query log lists the settings a query changed, so the count is there only if it was sent.
    expect(
      await statement(
        `SELECT Settings['max_threads'] FROM system.query_log WHERE query_id = '${queryId}' AND type = 'QueryFinish'`
      )
    ).toBe(`${admissionThreads}\n`);
  });

  test("a private project's snapshots stay out, though the table holds them", async () => {
    expect(await asReader()("PRIV")).toEqual([]);
    expect(
      await statement(`SELECT count() FROM ${database}.legion_state_events WHERE project = 'PRIV'`)
    ).toBe("2\n");
  });

  // The control: the copy of the role refuses a setting it does not list, as the store does, so the
  // first test fails if Activity's reader or this statement starts to send one.
  test("the role refuses a setting it does not list", async () => {
    // ClickHouse 164 is READONLY: "Cannot modify ... setting in readonly mode".
    await expect(asReader("&preferred_block_size_bytes=262144")("EXA")).rejects.toThrow(
      "ClickHouse 164"
    );
  });
});
