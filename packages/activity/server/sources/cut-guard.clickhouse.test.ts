import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { cutSessionsSql } from "./cut-guard";

const binary = process.env.ACTIVITY_CLICKHOUSE_LOCAL;
if (!binary)
  console.warn(
    "cut-guard.clickhouse.test.ts: the ClickHouse tests are skipped; set ACTIVITY_CLICKHOUSE_LOCAL to a clickhouse binary to run them."
  );

const scratch: string[] = [];
afterAll(() => {
  for (const path of scratch) rmSync(path, { recursive: true, force: true });
});

const observedAt = Date.UTC(2030, 4, 6, 12);
const hosts = 42;
const batches = 1_000;
const schema = `CREATE DATABASE transcripts;
  CREATE TABLE transcripts.loads (host LowCardinality(String), batch UInt64,
    loaded_at DateTime64(3, 'UTC'))
    ENGINE = ReplacingMergeTree(loaded_at) ORDER BY (host, batch);
  CREATE TABLE transcripts.resets (host LowCardinality(String), session_id String, raw_file String,
    batch UInt64, scope LowCardinality(Nullable(String)))
    ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file);`;
const host = (n: string) => `concat('host-', leftPad(toString((${n}) % ${hosts}), 2, '0'))`;
const session = (n: string) =>
  `concat('session-', leftPad(toString(${n}), 8, '0'), '-', lower(hex(cityHash64(${n}))))`;

/** Runs statements in a fresh process on `path`, with merges stopped so parts stay as written. */
function local(
  path: string,
  sql: string,
  params: [string, string][] = [],
  settings: string[] = []
) {
  const run = Bun.spawnSync(
    [
      binary ?? "clickhouse",
      "local",
      "--path",
      path,
      ...settings,
      ...params.map(([name, value]) => `--param_${name}=${value}`),
      "--multiquery",
      "--query",
      `SYSTEM STOP MERGES; ${sql}`,
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 120_000 }
  );
  return { ok: run.success, out: run.stdout.toString(), err: run.stderr.toString() };
}

function database() {
  const path = mkdtempSync(join(tmpdir(), "activity-cut-guard-"));
  scratch.push(path);
  const created = local(path, schema);
  if (!created.ok) throw new Error(`clickhouse local failed: ${created.err}`);
  return path;
}

const array = (values: readonly string[]) => `[${values.map((value) => `'${value}'`).join(",")}]`;
const keyParams = (keys: readonly [string, string][]): [string, string][] => [
  ["hosts", array(keys.map(([host]) => host))],
  ["sessions", array(keys.map(([, session]) => session))],
  ["observedAt", String(observedAt)],
];
const withFinal = (sql: string) => {
  const final = sql.replace("FROM transcripts.resets\n", "FROM transcripts.resets FINAL\n");
  expect(final).not.toBe(sql);
  return final;
};

test.skipIf(!binary)(
  "the guard's reset read stays within a small memory limit where FINAL over the same rows passes it",
  () => {
    const path = database();
    // Every host has committed loads; resets are mostly usage resets, as the store writes one at
    // each load, in 8 parts over all hosts, so FINAL has parts to merge on every host.
    const rows = 1_000_000;
    const parts = 8;
    const inserts = [
      `INSERT INTO transcripts.loads SELECT ${host("number")}, intDiv(number, ${hosts}) + 1,
        fromUnixTimestamp64Milli(toInt64(${observedAt} - 86400000 + intDiv(number, ${hosts}) * 60000), 'UTC')
        FROM numbers(${hosts * batches})`,
      ...Array.from(
        { length: parts },
        (_, part) => `INSERT INTO transcripts.resets
        SELECT ${host("s")}, ${session("s")},
          concat('/home/agent/.claude/projects/-work-src-legion-packages-activity/', ${session("s")}, '.jsonl'),
          1 + cityHash64(n, 1) % ${batches}, if(cityHash64(n, 2) % 100 = 0, NULL, 'usage')
        FROM (SELECT number + ${part * (rows / parts)} AS n, cityHash64(n, 3) % 200000 AS s
          FROM numbers(${rows / parts}))`
      ),
    ];
    const filled = local(path, inserts.join(";\n"));
    expect(filled.err).toBe("");
    expect(filled.ok).toBe(true);
    // One guard part: 2,048 keys over every host.
    const ids = local(path, `SELECT ${session("number")} FROM numbers(2048) FORMAT TSV`);
    const keys = ids.out
      .trim()
      .split("\n")
      .map((id, n): [string, string] => [`host-${String(n % hosts).padStart(2, "0")}`, id]);
    expect(keys).toHaveLength(2_048);
    const limit = ["--max_memory_usage", "100000000", "--max_threads", "16"];
    const sql = cutSessionsSql({});
    const read = local(path, sql, keyParams(keys), limit);
    expect(read.err).toBe("");
    expect(read.ok).toBe(true);
    // The same statement with FINAL on the reset read merges every row of the part's hosts.
    const final = local(path, withFinal(sql), keyParams(keys), limit);
    expect(final.ok).toBe(false);
    expect(final.err).toContain("MEMORY_LIMIT_EXCEEDED");
  },
  120_000
);

test.skipIf(!binary)(
  "the guard refuses a session whose batch wrote a full reset and then a usage reset of the same file",
  () => {
    const path = database();
    const h = "fixture-guard";
    // Batch 1 committed before the cut; batch 2 loaded after it.
    const written = local(
      path,
      `INSERT INTO transcripts.loads VALUES ('${h}', 1, fromUnixTimestamp64Milli(${observedAt - 60_000}, 'UTC')),
        ('${h}', 2, fromUnixTimestamp64Milli(${observedAt + 60_000}, 'UTC'));
      INSERT INTO transcripts.resets VALUES ('${h}', 'reset-then-usage', 'a.jsonl', 2, NULL),
        ('${h}', 'reset', 'b.jsonl', 2, NULL), ('${h}', 'usage', 'c.jsonl', 2, 'usage'),
        ('${h}', 'committed', 'd.jsonl', 1, NULL);
      INSERT INTO transcripts.resets VALUES ('${h}', 'reset-then-usage', 'a.jsonl', 2, 'usage');`
    );
    expect(written.err).toBe("");
    const keys = ["committed", "reset", "reset-then-usage", "usage"].map((id): [string, string] => [
      h,
      id,
    ]);
    const refused = (sql: string) => {
      const read = local(path, `${sql} FORMAT TSV`, keyParams(keys));
      expect(read.err).toBe("");
      return read.out.trim().split("\n");
    };
    const sql = cutSessionsSql({});
    expect(refused(sql)).toEqual([`${h}\treset\treset`, `${h}\treset-then-usage\treset`]);
    // FINAL keeps only the usage row the batch wrote last, and so hides the full reset.
    expect(refused(withFinal(sql))).toEqual([`${h}\treset\treset`]);
  },
  60_000
);
