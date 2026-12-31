import type { Database } from "bun:sqlite";
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { openModel } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import { createReader, type StoreReader } from "../../sources/store";
import {
  changedMessageSessionsSql,
  experimentMessageMigrations,
  experimentMessageRefresh,
  idleModelCostSql,
  messageHoursSql,
} from "./message-presence";
import { migrations } from "./storage";

const clickhouse = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;
if (!clickhouse)
  console.warn(
    "message-presence.clickhouse.test.ts: the store tests are skipped; set ACTIVITY_TEST_CLICKHOUSE_URL to a ClickHouse HTTP URL, such as http://127.0.0.1:8123/, to run them."
  );

const minute = 60_000;
const at = (iso: string) => Date.parse(iso);
const dayStart = at("2030-05-06T00:00:00Z");
const cutTo = at("2030-05-07T00:00:00Z");
const observed1 = cutTo + 4 * minute;
const observed2 = observed1 + 10 * minute;
const window = { from: at("2030-05-06T10:00:00Z"), to: at("2030-05-06T14:00:00Z") };
const loaded = at("2030-05-06T15:00:00Z");
const rigA = "rig-a";
const rigB = "rig-b";
const database = `activity_messages_${crypto.randomUUID().replaceAll("-", "")}`;
const names: Record<string, string> = {
  "transcripts.load_starts": `${database}.load_starts`,
  "transcripts.loads": `${database}.loads`,
  "transcripts.messages": `${database}.messages`,
  "transcripts.resets": `${database}.resets`,
  "events.session_batches": `${database}.session_batches`,
};
function local(sql: string) {
  const named = sql.replace(
    /\b(transcripts\.(?:load_starts|loads|messages|resets)|events\.session_batches)\b/g,
    (name) => names[name] ?? name
  );
  if (/\b(?:transcripts|events)\./.test(named)) throw new Error("A store table has no local name.");
  return named;
}

const tables = [
  `CREATE TABLE transcripts.load_starts (
    host LowCardinality(String), batch Int32, started_at DateTime64(3, 'UTC')
  ) ENGINE = MergeTree ORDER BY (host, batch)`,
  `CREATE TABLE transcripts.loads (
    host LowCardinality(String), batch Int32, loaded_at DateTime64(3, 'UTC')
  ) ENGINE = ReplacingMergeTree ORDER BY (host, batch)`,
  `CREATE TABLE transcripts.messages (
    session_id String, host LowCardinality(String), seq Int64, ts Nullable(DateTime64(3, 'UTC')),
    role LowCardinality(String), kind LowCardinality(String), text String, batch Int32
  ) ENGINE = MergeTree ORDER BY (kind, session_id, host, seq)`,
  `CREATE TABLE transcripts.resets (
    host LowCardinality(String), batch Int32, session_id String, raw_file String,
    scope LowCardinality(Nullable(String))
  ) ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)`,
  `CREATE TABLE events.session_batches (
    host LowCardinality(String), batch Int32, session_id String
  ) ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id)`,
];

async function statement(sql: string) {
  const response = await fetch(clickhouse ?? "", {
    method: "POST",
    body: local(sql),
    signal: AbortSignal.timeout(30_000),
  });
  if (!response.ok) throw new Error(`ClickHouse refused the store rows: ${await response.text()}`);
}

const time = (ms: number | null) =>
  ms === null ? "NULL" : `fromUnixTimestamp64Milli(${ms}, 'UTC')`;
let seq = 0;
const messages: string[] = [];
const batches = new Set<string>();
function message(
  host: string,
  session: string,
  ts: number | null,
  batch: number,
  kind = "assistant"
) {
  messages.push(
    `('${session}', '${host}', ${++seq}, ${time(ts)}, '${kind}', '${kind}', 'made-up text', ${batch})`
  );
  batches.add(`('${host}', ${batch}, '${session}')`);
}

const reader = createReader({ TRANSCRIPT_STORE_URL: clickhouse ?? "http://127.0.0.1:1/" });
const read: StoreReader = (sql, params, decode, signal, seconds, id) =>
  reader(local(sql), params, decode, signal, seconds, id);
const rows = async <T>(sql: string, params: Record<string, string | number | string[]>) =>
  await Array.fromAsync(read(sql, params, (raw) => raw as T, AbortSignal.timeout(30_000), 30));

let created = false;

async function prepareStore() {
  await statement("CREATE DATABASE IF NOT EXISTS transcripts");
  await statement(`CREATE DATABASE ${database}`);
  created = true;
  for (const sql of tables) await statement(sql);
  message(rigA, "chatty", at("2030-05-06T11:30:00Z"), 1);
  message(rigA, "tools-only", at("2030-05-06T12:10:00Z"), 1, "tool_result");
  message(rigA, "edge-end", window.to, 1);
  message(rigA, "before", dayStart - 1, 1);
  message(rigA, "untimed", null, 1);
  message(rigA, "neighbour", at("2030-05-06T11:00:00Z"), 1);
  message(rigB, "chatty", at("2030-05-06T11:00:00Z"), 1);
  message(rigA, "held", at("2030-05-06T12:30:00Z"), 3);
  message(rigA, "late", at("2030-05-06T12:00:00Z"), 2);
  message(rigA, "edge-cut", at("2030-05-06T12:00:00Z"), 4);
  message(rigA, "reset", at("2030-05-06T11:00:00Z"), 1);
  await statement(
    `INSERT INTO transcripts.messages (session_id, host, seq, ts, role, kind, text, batch) VALUES ${messages.join(", ")}`
  );
  await statement(
    `INSERT INTO events.session_batches (host, batch, session_id) VALUES ${[...batches].join(", ")}`
  );
  await statement(`INSERT INTO transcripts.loads (host, batch, loaded_at) VALUES
      ('${rigA}', 1, ${time(loaded)}), ('${rigB}', 1, ${time(loaded)}),
      ('${rigA}', 2, ${time(observed1 + minute)}), ('${rigA}', 4, ${time(observed1)}),
      ('${rigA}', 5, ${time(observed1 + 2 * minute)}), ('${rigA}', 6, ${time(observed1 + 150_000)}),
      ('${rigA}', 7, ${time(observed1 - minute)}), ('${rigB}', 8, ${time(observed1 + minute)})`);
  await statement(`INSERT INTO transcripts.resets (host, batch, session_id, raw_file, scope) VALUES
      ('${rigA}', 5, 'reset', 'made-up.jsonl', NULL), ('${rigA}', 6, 'usage-reset', 'made-up.jsonl', 'usage'),
      ('${rigA}', 7, 'old-reset', 'made-up.jsonl', NULL), ('${rigB}', 8, 'other-host', 'made-up.jsonl', NULL)`);
}

describe.skipIf(!clickhouse)("the message read on a store", () => {
  let setup: Promise<void> | undefined;
  beforeAll(() => {
    setup = prepareStore();
    return setup;
  });
  afterAll(async () => {
    await setup?.catch(() => {});
    if (created) await statement(`DROP DATABASE ${database}`);
  });

  test("the hours read holds each asked session's committed messages of any kind from the window's start, with a null hour for one with no time, and nothing else", async () => {
    const asked = [
      "chatty",
      "tools-only",
      "edge-end",
      "before",
      "untimed",
      "held",
      "late",
      "edge-cut",
      "quiet",
    ];
    const answer = await rows<{ host: string; sessionId: string; hour: number | string | null }>(
      messageHoursSql,
      {
        hosts: asked.map(() => rigA),
        sessions: asked,
        from: dayStart,
        observedAt: observed1,
      }
    );
    expect(
      answer.map((row) => [row.sessionId, row.hour === null ? null : Number(row.hour)])
    ).toEqual([
      ["chatty", at("2030-05-06T11:00:00Z")],
      ["edge-end", window.to],
      ["tools-only", at("2030-05-06T12:00:00Z")],
      ["untimed", null],
    ]);
    expect(new Set(answer.map((row) => row.host))).toEqual(new Set([rigA]));
  });

  test("a later read adds the now committed late message and keeps a committed message the store still holds after its session resets", async () => {
    const answer = await rows<{ sessionId: string }>(messageHoursSql, {
      hosts: [rigA, rigA, rigA],
      sessions: ["late", "held", "reset"],
      from: dayStart,
      observedAt: observed1 + 3 * minute,
    });
    expect(answer.map((row) => row.sessionId)).toEqual(["late", "reset"]);
  });

  test("the changed read names the sessions of the batches loaded in its period and of their resets, other than usage resets, on its hosts", async () => {
    const answer = await rows<{ host: string; sessionId: string }>(changedMessageSessionsSql, {
      hosts: [rigA],
      previous: observed1,
      observedAt: observed1 + 3 * minute,
    });
    expect(answer.map((row) => [row.host, row.sessionId])).toEqual([
      [rigA, "edge-cut"],
      [rigA, "late"],
      [rigA, "reset"],
    ]);
  });

  test("the step and the proof on this store: a quiet member is idle, a member with a committed message is not, and a message committed at or after the cut counts from the next cut", async () => {
    const model = openModel(":memory:", [...migrations, ...experimentMessageMigrations]);
    for (const [host, session] of [
      [rigA, "quiet"],
      [rigA, "chatty"],
      [rigA, "tools-only"],
      [rigA, "edge-end"],
      [rigA, "untimed"],
      [rigA, "late"],
      [rigA, "edge-cut"],
    ] as const)
      model.db.run(
        "INSERT INTO experiment_memberships VALUES ('exp-trial-a', ?, ?, NULL, 'prover', ?, NULL, '[\"experiment_path\"]')",
        [host, session, dayStart]
      );
    const step = [experimentMessageRefresh(read)];
    const publish = async (id: string, observedAt: number) => {
      const cut = { from: dayStart, to: cutTo, observedAt, previous: null };
      const prepared = await prepareSurfaces(
        model.db,
        surfaceGenerationRead(model.db, "experiment_memberships"),
        step,
        cut,
        new AbortController().signal,
        60_000
      );
      model.db.transaction(() => {
        model.db.run("UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?", [
          id,
          cut.from,
          cut.to,
          observedAt,
        ]);
        model.db.run("DELETE FROM coverage");
        model.db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, 'complete', NULL, ?)", [
          rigA,
          cutTo,
          cutTo,
        ]);
        writeSurfaces(model.db, prepared, id, observedAt, 60_000);
      })();
    };
    const idle = (db: Database, session: string) =>
      db
        .query<{ v: number }, Record<string, string | number>>(
          `SELECT ${idleModelCostSql(db, "k")} AS v FROM (SELECT $host AS host, $session AS session_id) k`
        )
        .get({ host: rigA, session, from: window.from, to: window.to })?.v;
    await publish("g1", observed1);
    const first = Object.fromEntries(
      ["quiet", "chatty", "tools-only", "edge-end", "untimed", "late", "edge-cut"].map((s) => [
        s,
        idle(model.db, s),
      ])
    );
    await publish("g2", observed2);
    const second = Object.fromEntries(
      ["late", "edge-cut", "quiet"].map((s) => [s, idle(model.db, s)])
    );
    expect({ first, second }).toEqual({
      first: {
        quiet: 1,
        chatty: 0,
        "tools-only": 0,
        "edge-end": 1,
        untimed: 0,
        late: 1,
        "edge-cut": 1,
      },
      second: { late: 0, "edge-cut": 0, quiet: 1 },
    });
    model.close();
  });
});
