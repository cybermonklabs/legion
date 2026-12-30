import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { utcNanos } from "../../../shared/experiment-window";
import { createReader, type StoreReader } from "../../sources/store";
import { changedTimeSplitSessionsSql } from "./time-split-refresh";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "time-split-refresh.clickhouse.test.ts: the store tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

function ms(time: string) {
  const ns = utcNanos(time);
  if (typeof ns === "string") throw new Error(`${time} is not a time: ${ns}`);
  return Number(ns / 1_000_000n);
}
const minute = 60_000;
const previous = ms("2030-05-06T12:00:00Z");
const observedAt = ms("2030-05-06T12:10:00Z");
const asked = "box-1";
const database = `activity_time_split_${crypto.randomUUID().replaceAll("-", "")}`;
const names: Record<string, string> = {
  "transcripts.loads": `${database}.loads`,
  "transcripts.resets": `${database}.resets`,
  "events.session_batches": `${database}.session_batches`,
};
function local(sql: string) {
  const named = sql.replace(
    /\b(transcripts\.(?:loads|resets)|events\.session_batches)\b/g,
    (name) => names[name] ?? name
  );
  if (/\b(?:transcripts|events)\./.test(named)) throw new Error("A store table has no local name.");
  return named;
}

// The store's DDL. A test store has one replica, so each engine is the unreplicated one.
const tables = [
  `CREATE TABLE transcripts.loads (
    host LowCardinality(String), batch Int32, loaded_at DateTime64(3, 'UTC'), parts UInt32,
    reset_sessions UInt32, content String DEFAULT ''
  ) ENGINE = ReplacingMergeTree(loaded_at) ORDER BY (host, batch)
  SETTINGS enable_block_number_column = 1`,
  `CREATE TABLE transcripts.resets (
    host LowCardinality(String), batch Int32, session_id String, raw_file String,
    scope LowCardinality(Nullable(String))
  ) ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)`,
  `CREATE TABLE events.session_batches (
    host LowCardinality(String), batch Int32, session_id String
  ) ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id)`,
];

const period = `host IN {hosts:Array(String)}
      AND loaded_at >= fromUnixTimestamp64Milli({previous:Int64}, 'UTC')
      AND loaded_at < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')`;
const sessionsOf = (loaded: string) => `WITH (${loaded}) AS loaded
  SELECT toString(host) AS host, session_id AS sessionId, max(reset) AS reset FROM (
    SELECT host, session_id, toUInt8(0) AS reset FROM events.session_batches
    WHERE (host, batch) IN (SELECT arrayJoin(loaded))
    UNION ALL
    SELECT host, session_id, toUInt8(1) FROM transcripts.resets FINAL
    WHERE (host, batch) IN (SELECT arrayJoin(loaded)) AND ifNull(scope, '') != 'usage'
  )
  GROUP BY host, sessionId
  ORDER BY host, sessionId`;
/**
 * The change read as it was with FINAL, written out here so that the reference answer does not
 * move with the production text.
 */
const finalRead = sessionsOf(
  `SELECT groupArray((host, batch)) FROM transcripts.loads FINAL WHERE ${period}`
);
const grouped = (having: string) =>
  sessionsOf(`SELECT groupArray((host, batch)) FROM (
    SELECT host, batch FROM transcripts.loads
    WHERE (host, batch) IN (SELECT host, batch FROM transcripts.loads WHERE ${period})
    GROUP BY host, batch ${having})`);
// The controls: forms that keep a batch by an older load than FINAL does.
const withoutHaving = grouped("");
const withMin = grouped(
  "HAVING min(loaded_at) < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')"
);

/** A batch of one session, with its loads in the order they are written, one insert each. */
type Case = { session: string; why: string; loads: readonly number[]; counted: boolean };
const cases: Case[] = [
  {
    session: "in-window",
    why: "loaded only in the period",
    loads: [previous + minute],
    counted: true,
  },
  {
    session: "reloaded-into-window",
    why: "loaded before the period and again in it",
    loads: [previous - 60 * minute, previous + 2 * minute],
    counted: true,
  },
  {
    session: "reloaded-at-cut",
    why: "loaded in the period and again at the cut, so its newest load is the next period's",
    loads: [previous + 3 * minute, observedAt],
    counted: false,
  },
  {
    session: "reloaded-after-cut",
    why: "loaded in the period and again after the cut",
    loads: [previous + 4 * minute, observedAt + 5 * minute],
    counted: false,
  },
  {
    session: "before-only",
    why: "loaded only before the period",
    loads: [previous - 10 * minute],
    counted: false,
  },
  {
    session: "after-only",
    why: "loaded only after the cut",
    loads: [observedAt + 10 * minute],
    counted: false,
  },
  {
    session: "equal-versions",
    why: "loaded twice in the period with the same load time",
    loads: [previous + 5 * minute, previous + 5 * minute],
    counted: true,
  },
  {
    session: "older-replay-in-window",
    why: "loaded in the period, then written again with an older load time, which does not replace it",
    loads: [previous + 6 * minute, previous - 30 * minute],
    counted: true,
  },
  {
    session: "out-of-order-across-cut",
    why: "loaded after the cut, then inserted later with an earlier load time in the period, so the version loaded_at, not the later insert, keeps the load after the cut",
    loads: [observedAt + 6 * minute, previous + 7 * minute],
    counted: false,
  },
  {
    session: "at-previous",
    why: "loaded exactly at the period's start",
    loads: [previous],
    counted: true,
  },
  { session: "at-observed", why: "loaded exactly at the cut", loads: [observedAt], counted: false },
];
const batchOf = (session: string) => cases.findIndex((c) => c.session === session) + 1;
const otherHostBatch = cases.length + 1;

async function statement(sql: string) {
  const response = await fetch(clickhouse ?? "", {
    method: "POST",
    body: local(sql),
    signal: AbortSignal.timeout(30_000),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`ClickHouse refused a statement: ${text}`);
  return text;
}

const reader = createReader({ TRANSCRIPT_STORE_URL: clickhouse ?? "http://127.0.0.1:1/" });
const read: StoreReader = (sql, params, decode, signal, seconds, id) =>
  reader(local(sql), params, decode, signal, seconds, id);
type Row = { host: string; sessionId: string; reset: number };
const sessions = async (sql: string) =>
  await Array.fromAsync(
    read(
      sql,
      { hosts: [asked], previous, observedAt },
      (raw) => raw as Row,
      AbortSignal.timeout(30_000),
      30
    )
  );

let created = false;
let loadsWritten = 0;
async function prepareStore() {
  await statement("CREATE DATABASE IF NOT EXISTS transcripts");
  await statement(`CREATE DATABASE ${database}`);
  created = true;
  for (const sql of tables) await statement(sql);
  // Unmerged parts hold the older loads beside the newer ones, which is what FINAL resolves.
  await statement("SYSTEM STOP MERGES transcripts.loads");
  const load = async (host: string, batch: number, at: number) => {
    await statement(
      `INSERT INTO transcripts.loads (host, batch, loaded_at, parts, reset_sessions) VALUES ('${host}', ${batch}, fromUnixTimestamp64Milli(${at}, 'UTC'), 1, 0)`
    );
    loadsWritten++;
  };
  for (const [i, { loads }] of cases.entries())
    for (const at of loads) await load(asked, i + 1, at);
  await load("box-2", otherHostBatch, previous + minute);
  const batches = [
    ...cases.map(({ session }) => `('${asked}', ${batchOf(session)}, '${session}')`),
    `('box-2', ${otherHostBatch}, 'other-host')`,
  ];
  await statement(
    `INSERT INTO events.session_batches (host, batch, session_id) VALUES ${batches.join(", ")}`
  );
  await statement(`INSERT INTO transcripts.resets (host, batch, session_id, raw_file, scope) VALUES
      ('${asked}', ${batchOf("in-window")}, 'reset-named', 'made-up.jsonl', NULL),
      ('${asked}', ${batchOf("reloaded-into-window")}, 'usage-only', 'made-up.jsonl', 'usage'),
      ('${asked}', ${batchOf("reloaded-at-cut")}, 'reset-of-uncounted', 'made-up.jsonl', NULL)`);
}

describe.skipIf(!clickhouse)("the time split's change read on a store", () => {
  let setup: Promise<void> | undefined;
  const answers: Record<"change" | "final" | "withoutHaving" | "withMin", Row[]> = {
    change: [],
    final: [],
    withoutHaving: [],
    withMin: [],
  };
  beforeAll(() => {
    setup = (async () => {
      await prepareStore();
      answers.change = await sessions(changedTimeSplitSessionsSql);
      answers.final = await sessions(finalRead);
      answers.withoutHaving = await sessions(withoutHaving);
      answers.withMin = await sessions(withMin);
    })();
    return setup;
  });
  afterAll(async () => {
    await setup?.catch(() => {});
    if (created) await statement(`DROP DATABASE ${database}`);
  });

  test("every load is its own active part, so the reads meet each batch's versions unmerged", async () => {
    const parts = await statement(
      `SELECT count() FROM system.parts WHERE database = '${database}' AND table = 'loads' AND active FORMAT TSV`
    );
    expect(Number(parts.trim())).toBe(loadsWritten);
  });

  test("the loads table's version column is loaded_at, with no second parameter, so FINAL keeps the greatest loaded_at and not the last insert", async () => {
    const engine = await statement(
      `SELECT engine_full FROM system.tables WHERE database = '${database}' AND name = 'loads' FORMAT TSV`
    );
    expect(engine.match(/^ReplacingMergeTree\(([^)]*)\)/)?.[1]).toBe("loaded_at");
  });

  test("the loads table has exactly the store's six columns, so no is_deleted or sign column lets FINAL drop a batch", async () => {
    const columns = await statement(
      `SELECT name FROM system.columns WHERE database = '${database}' AND table = 'loads' ORDER BY position FORMAT TSV`
    );
    expect(columns.trim().split("\n")).toEqual([
      "host",
      "batch",
      "loaded_at",
      "parts",
      "reset_sessions",
      "content",
    ]);
  });

  test("the change read names the sessions of the batches whose newest load is in the period, and of their resets other than usage resets", () => {
    expect(answers.change).toEqual([
      { host: asked, sessionId: "at-previous", reset: 0 },
      { host: asked, sessionId: "equal-versions", reset: 0 },
      { host: asked, sessionId: "in-window", reset: 0 },
      { host: asked, sessionId: "older-replay-in-window", reset: 0 },
      { host: asked, sessionId: "reloaded-into-window", reset: 0 },
      { host: asked, sessionId: "reset-named", reset: 1 },
    ]);
  });

  test("the change read gives the FINAL read's answer", () => {
    expect(answers.change).toEqual(answers.final);
  });

  for (const { session, why, counted } of cases)
    test(`${session}, ${why}: ${counted ? "counted" : "not counted"}`, () => {
      const names = (answer: Row[]) => answer.some((row) => row.sessionId === session);
      expect({ change: names(answers.change), final: names(answers.final) }).toEqual({
        change: counted,
        final: counted,
      });
    });

  test("the comparison sees a difference: with no HAVING, or with min for max, a batch loaded again at the cut is counted", () => {
    const names = (answer: Row[]) => answer.some((row) => row.sessionId === "reloaded-at-cut");
    expect([answers.final, answers.withoutHaving, answers.withMin].map(names)).toEqual([
      false,
      true,
      true,
    ]);
    expect(answers.withoutHaving).not.toEqual(answers.final);
    expect(answers.withMin).not.toEqual(answers.final);
  });
});
