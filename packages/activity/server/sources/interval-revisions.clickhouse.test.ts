import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { queries } from "./queries";

const binary = process.env.ACTIVITY_CLICKHOUSE_LOCAL;
if (!binary)
  console.warn(
    "interval-revisions.clickhouse.test.ts: the ClickHouse tests are skipped; set ACTIVITY_CLICKHOUSE_LOCAL to a clickhouse binary to run them."
  );

const scratch: string[] = [];
afterAll(() => {
  for (const path of scratch) rmSync(path, { recursive: true, force: true });
});

const observedAt = Date.UTC(2030, 4, 6, 12);
const hosts = 8;
const loadsPerHost = 25_000;
const sessions = 256;
const batchesPerSession = 4;
const time = (ms: number) => `fromUnixTimestamp64Milli(toInt64(${ms}), 'UTC')`;
const host = (n: string) => `concat('host-', leftPad(toString((${n}) % ${hosts}), 2, '0'))`;
const session = (n: string) => `concat('session-', leftPad(toString(${n}), 8, '0'))`;
const schema = `CREATE DATABASE events;
  CREATE DATABASE transcripts;
  CREATE TABLE events.session_intervals_epochs (epoch UInt32, classifier String,
    at DateTime64(3, 'UTC')) ENGINE = MergeTree ORDER BY epoch;
  CREATE TABLE events.session_batches (host LowCardinality(String), batch Int32, session_id String)
    ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id);
  CREATE TABLE events.session_invalidations (at DateTime64(3, 'UTC'), host LowCardinality(String),
    session_id String) ENGINE = MergeTree ORDER BY (host, session_id)
    SETTINGS enable_block_number_column = 1;
  CREATE TABLE events.session_state_sets (host LowCardinality(String), session_id String,
    outcome LowCardinality(String), cut_loads Int64, cut_inval Int64, epoch UInt32,
    classifier LowCardinality(String), version UInt64,
    intervals Array(Tuple(state LowCardinality(String), started_at DateTime64(3, 'UTC'),
      ended_at DateTime64(3, 'UTC'), clock LowCardinality(String), counted UInt8)))
    ENGINE = ReplacingMergeTree(version) ORDER BY (host, session_id, outcome);
  CREATE TABLE transcripts.loads (host LowCardinality(String), batch Int32,
    loaded_at DateTime64(3, 'UTC')) ENGINE = ReplacingMergeTree ORDER BY (host, batch)
    SETTINGS enable_block_number_column = 1`;

/**
 * Creates the tables and runs `statements` after them in one fresh process, with merges stopped so
 * parts stay as written. One process per case keeps the case far below the test timeout: each
 * start of `clickhouse local` takes most of a second on a busy machine.
 */
function local(statements: readonly string[], params: [string, string][]) {
  const path = mkdtempSync(join(tmpdir(), "activity-interval-revisions-"));
  scratch.push(path);
  const run = Bun.spawnSync(
    [
      binary ?? "clickhouse",
      "local",
      "--path",
      path,
      ...params.map(([name, value]) => `--param_${name}=${value}`),
      "--multiquery",
      "--query",
      ["SYSTEM STOP MERGES", schema, ...statements].join(";\n"),
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 10_000 }
  );
  return { ok: run.success, out: run.stdout.toString(), err: run.stderr.toString() };
}

const array = (values: readonly string[]) => `[${values.map((value) => `'${value}'`).join(",")}]`;
const loadsBound = "\n        AND (l.host, l.batch) IN (SELECT host, batch FROM member_batches)";

test.skipIf(!binary)(
  "the classifier revisions read joins only the loads of the named sessions' batches, within a small memory limit that the join of every load passes",
  () => {
    // Each host has a long history of loads, and the named sessions wrote their batches near its
    // newest loads, as sessions of a recent window do. Session 0 also names a batch that has no
    // load yet, so it is not certified. With the join sides kept as written, the join's right side
    // holds the loads it reads: here the read takes under 10 MB with the bound and over 14 MB
    // without it, so the first passes a 12 MB limit and the second does not.
    const inserts = [
      `INSERT INTO events.session_intervals_epochs VALUES (7, 'fixture', ${time(observedAt - 86_400_000)})`,
      `INSERT INTO transcripts.loads SELECT ${host("number")}, intDiv(number, ${hosts}) + 1,
        ${time(observedAt - 3_600_000)} FROM numbers(${hosts * loadsPerHost})`,
      `INSERT INTO events.session_batches
        SELECT ${host(`intDiv(number, ${batchesPerSession})`)},
          ${loadsPerHost} - number % ${batchesPerSession} - intDiv(number, ${batchesPerSession * hosts}),
          ${session(`intDiv(number, ${batchesPerSession})`)}
        FROM numbers(${sessions * batchesPerSession})`,
      `INSERT INTO events.session_batches VALUES ('host-00', ${loadsPerHost + 1}, 'session-00000000')`,
      `INSERT INTO events.session_state_sets
        SELECT ${host("number")}, ${session("number")}, 'ok', 1000000, 0, 7, 'fixture', 1, []
        FROM numbers(${sessions})`,
    ];
    const sql = queries.selectedIntervalRevisions;
    const unbounded = sql.replace(loadsBound, "");
    const passed = "the bounded read passed";
    // The process stops at the first statement that fails, so the mark shows the read passed the
    // limit, and the error after it comes from the same read without its loads bound.
    const run = local(
      [
        ...inserts,
        "SET max_memory_usage = 12000000, max_threads = 1, query_plan_join_swap_table = 0, calculate_text_stack_trace = 0",
        `SELECT count(), sum(certified), sum(refused) FROM (${sql}) FORMAT TSV`,
        `SELECT '${passed}'`,
        `SELECT count() FROM (${unbounded}) FORMAT Null`,
      ],
      [
        [
          "hosts",
          array(
            Array.from({ length: sessions }, (_, n) => `host-${String(n % hosts).padStart(2, "0")}`)
          ),
        ],
        [
          "sessions",
          array(
            Array.from({ length: sessions }, (_, n) => `session-${String(n).padStart(8, "0")}`)
          ),
        ],
        ["observedAt", String(observedAt)],
      ]
    );
    expect(run.out.trim().split("\n")).toEqual([`${sessions}\t${sessions - 1}\t0`, passed]);
    expect(unbounded).not.toBe(sql);
    expect(run.ok).toBe(false);
    expect(run.err).toContain("MEMORY_LIMIT_EXCEEDED");
  }
);
