import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { queries } from "./source";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
// The CI targets (BUILD.bazel bun_test_pulls_store_*) name the server's ClickHouse release.
const release = process.env.ACTIVITY_TEST_CLICKHOUSE_RELEASE;
if (release && !clickhouse)
  throw new Error(`ACTIVITY_TEST_CLICKHOUSE_RELEASE is ${release}, but no ClickHouse URL is set.`);
if (!clickhouse)
  console.warn(
    "bounded-reads.clickhouse.test.ts: the store tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

// The newest-receipt and listed workflow reads of a batch of pull requests keep, in their GROUP BY
// and JOIN state, only the workflow attempts, recorded heads and jobs of that batch. A read that
// aggregates every attempt, head or job of the repository grows with all of its CI history, and
// the store refuses it for memory once that history is large. The store here holds 20 selected pull
// requests and 6,000 others, each with its head delivery, 2 workflow attempts and a job per attempt.
// Each read runs with limits of 1,000 rows on its GROUP BY and JOIN state, which the batch's few
// rows fit and the others' 6,000 heads and 12,000 attempts and jobs do not, even split over the
// reader's 2 threads.
const database = `activity_pulls_${crypto.randomUUID().replaceAll("-", "")}`;
const tables = {
  "events.github_deliveries_public": `fact_key String, repository String, kind LowCardinality(String),
    action LowCardinality(String), number UInt64, received_at DateTime64(3, 'UTC'), payload String,
    written_at DateTime64(3, 'UTC')`,
  "events.ci_runs_public": `repository String, run_id UInt64, run_attempt UInt32, action_rank UInt8,
    status LowCardinality(String), conclusion LowCardinality(String), name String,
    event LowCardinality(String), head_sha String, pull_requests Array(UInt64),
    created_at Nullable(DateTime64(3, 'UTC')), run_started_at Nullable(DateTime64(3, 'UTC')),
    received_at DateTime64(3, 'UTC'), written_at DateTime64(3, 'UTC')`,
  "events.ci_jobs_public": `repository String, run_id UInt64, run_attempt UInt32, job_id UInt64,
    action_rank UInt8, status LowCardinality(String), conclusion LowCardinality(String), name String,
    head_sha String, created_at Nullable(DateTime64(3, 'UTC')), started_at Nullable(DateTime64(3, 'UTC')),
    completed_at Nullable(DateTime64(3, 'UTC')), received_at DateTime64(3, 'UTC'),
    written_at DateTime64(3, 'UTC')`,
};
type Table = keyof typeof tables;
// The store's sort keys.
const orders: Record<Table, string> = {
  "events.github_deliveries_public": "(repository, fact_key)",
  "events.ci_runs_public": "(repository, run_id, run_attempt)",
  "events.ci_jobs_public": "(repository, run_id, run_attempt, job_id)",
};

function local(sql: string) {
  const named = sql.replace(/\bevents\.([a-z_]+)\b/g, (name, table: string) =>
    name in tables ? `${database}.${table}` : name
  );
  if (/\bevents\./.test(named)) throw new Error("A store table has no local name.");
  return named;
}

type Value = number | string | readonly (string | number)[];
async function send(
  sql: string,
  params: Record<string, Value> = {},
  settings: Record<string, string> = {}
) {
  const url = new URL(clickhouse ?? "");
  for (const [name, value] of Object.entries(params))
    url.searchParams.set(
      `param_${name}`,
      typeof value === "object"
        ? `[${value.map((item) => (typeof item === "string" ? `'${item}'` : String(item))).join(",")}]`
        : String(value)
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

const repo = "example/widgets";
const selected = 20;
const others = 6_000;
const attempts = 2;
const observedAt = 1_900_000_000_000;
const start = observedAt - 3 * 3_600_000;
const window = { observedAt, from: observedAt - 8 * 86_400_000 };
// Pull request `i` (number i + 1) has its head delivery at start + i s, its attempts `a` (run
// 1000 + 2i + a) created 100 ms and received 200 + a ms after it, and each attempt's job received
// 300 + a ms after it: its newest receipt is its second job's, 301 ms after its head delivery.
const time = (ms: string) => `fromUnixTimestamp64Milli(toInt64(${ms}), 'UTC')`;
const pullAt = (i: string, ms: number | string) => time(`${start} + ${i} * 1000 + ${ms}`);
const sha = (i: string) => `lower(hex(SHA1(toString(${i}))))`;
const run = "intDiv(number, 2)";
const rows: Record<Table, string> = {
  "events.github_deliveries_public": `SELECT concat('pr-', toString(number)), '${repo}', 'pr', 'opened',
      number + 1, ${pullAt("number", 0)},
      concat('{"head_sha":"', ${sha("number")}, '","updated_at":"2030-03-17T00:00:00Z","state":"open"}'),
      ${time(String(observedAt))}
    FROM numbers(${selected + others})`,
  "events.ci_runs_public": `SELECT '${repo}', 1000 + number, 1, 3, 'completed', 'success', 'CI',
      'pull_request', ${sha(run)}, [${run} + 1], ${pullAt(run, 100)}, ${pullAt(run, 100)},
      ${pullAt(run, "200 + number % 2")}, ${time(String(observedAt))}
    FROM numbers(${(selected + others) * attempts})`,
  "events.ci_jobs_public": `SELECT '${repo}', 1000 + number, 1, (1000 + number) * 10, 3, 'completed',
      'success', 'build', ${sha(run)}, ${pullAt(run, 110)}, ${pullAt(run, 120)}, ${pullAt(run, 130)},
      ${pullAt(run, "300 + number % 2")}, ${time(String(observedAt))}
    FROM numbers(${(selected + others) * attempts})`,
};

const numbers = Array.from({ length: selected }, (_, i) => i + 1);
const listed = { ...window, repos: numbers.map(() => repo), numbers };
const limits = {
  max_threads: "2",
  max_rows_to_group_by: "1000",
  group_by_overflow_mode: "throw",
  max_rows_in_join: "1000",
  join_overflow_mode: "throw",
  // Last, as the activity store's reader sends it: the statement itself may change no setting.
  readonly: "1",
};

async function answer(sql: string) {
  const body = await send(`${sql}\nFORMAT JSONEachRow`, listed, {
    ...limits,
    output_format_json_quote_64bit_integers: "0",
  });
  return body
    .split("\n")
    .filter((line) => line.trim())
    .map((line) => JSON.parse(line) as Record<string, unknown>);
}

const runsOf = (number: number) =>
  Array.from({ length: attempts }, (_, a) => String(1000 + (number - 1) * attempts + a));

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
    await send(
      `CREATE TABLE ${table} (${columns}) ENGINE = MergeTree ORDER BY ${orders[table as Table]}`
    );
  for (const [table, select] of Object.entries(rows)) await send(`INSERT INTO ${table} ${select}`);
}

describe.skipIf(!clickhouse)(
  "the Pulls reads of a batch, on a store with a long CI history",
  () => {
    let setup: Promise<void> | undefined;
    beforeAll(() => {
      setup = prepareStore();
      return setup;
    });
    afterAll(async () => {
      await setup?.catch(() => {});
      if (created) await send(`DROP DATABASE ${database}`);
    });

    test("the newest receipts keep only the batch's attempts, heads and jobs", async () => {
      const newest = await answer(queries.newestListed);
      expect(newest.sort((a, b) => Number(a.number) - Number(b.number))).toEqual(
        numbers.map((number) => ({ repo, number, newest: start + (number - 1) * 1000 + 301 }))
      );
    });

    test("the listed workflow attempts keep only the batch's attempts and heads", async () => {
      const runs = await answer(queries.listed.runs);
      expect(runs.map(({ id, pulls }) => [id, pulls]).sort()).toEqual(
        numbers.flatMap((number) => runsOf(number).map((id) => [id, [number]])).sort()
      );
    });

    test("the listed workflow jobs keep only the batch's attempts, heads and jobs", async () => {
      const jobs = await answer(queries.listed.jobs);
      expect(jobs.map(({ id, runId }) => [id, runId]).sort()).toEqual(
        numbers.flatMap((number) => runsOf(number).map((id) => [`${id}0`, id])).sort()
      );
    });
  }
);
