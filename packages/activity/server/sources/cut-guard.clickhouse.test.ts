import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { cutSessionsSql } from "./cut-guard";
import { inline, quote, runOn, storeTest } from "./store-fixture.test-helper";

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
const batches = 200;
const schema = `CREATE DATABASE transcripts;
  CREATE TABLE transcripts.loads (host LowCardinality(String), batch UInt64,
    loaded_at DateTime64(3, 'UTC'))
    ENGINE = ReplacingMergeTree(loaded_at) ORDER BY (host, batch);
  CREATE TABLE transcripts.resets (host LowCardinality(String), session_id String, raw_file String,
    batch UInt64, scope LowCardinality(Nullable(String)))
    ENGINE = ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)`;
const host = (n: string) => `concat('host-', leftPad(toString((${n}) % ${hosts}), 2, '0'))`;
const session = (n: string) => `concat('session-', leftPad(toString(${n}), 8, '0'))`;
const sessionId = (n: number) => `session-${String(n).padStart(8, "0")}`;

/**
 * Creates the tables and runs `statements` after them in one fresh process, with merges stopped so
 * parts stay as written. One process per case keeps each case far below the test timeout: each
 * start of `clickhouse local` takes most of a second on a busy machine.
 */
function local(statements: readonly string[], params: [string, string][] = []) {
  const path = mkdtempSync(join(tmpdir(), "activity-cut-guard-"));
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
    // Every host has committed loads; resets are mostly usage resets, as the store writes one at
    // each load, in four parts over all hosts, so FINAL has parts to merge on every host. At this
    // size the read takes about 11 MB and the read with FINAL about 37 MB, so the first passes a
    // 20 MB limit and the second does not; FINAL's share grows with the table.
    const rows = 60_000;
    const parts = 4;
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
    // One guard part: 2,048 keys over every host.
    const keys = Array.from({ length: 2_048 }, (_, n): [string, string] => [
      `host-${String(n % hosts).padStart(2, "0")}`,
      sessionId(n),
    ]);
    const sql = cutSessionsSql({});
    const passed = "the guard read passed";
    // The process stops at the first statement that fails, so the mark shows the guard's read
    // passed the limit, and the error after it comes from the same statement with FINAL.
    const run = local(
      [
        ...inserts,
        "SET max_memory_usage = 20000000, max_threads = 4, calculate_text_stack_trace = 0",
        `${sql} FORMAT Null`,
        `SELECT '${passed}'`,
        `${withFinal(sql)} FORMAT Null`,
      ],
      keyParams(keys)
    );
    expect(run.out.trim()).toBe(passed);
    expect(run.ok).toBe(false);
    expect(run.err).toContain("MEMORY_LIMIT_EXCEEDED");
  }
);

test.skipIf(!binary)(
  "the guard refuses a session whose batch wrote a full reset and then a usage reset of the same file",
  () => {
    const h = "fixture-guard";
    const keys = ["committed", "reset", "reset-then-usage", "usage"].map((id): [string, string] => [
      h,
      id,
    ]);
    const sql = cutSessionsSql({});
    const between = "-- with FINAL --";
    // Batch 1 committed before the cut; batch 2 loaded after it.
    const run = local(
      [
        `INSERT INTO transcripts.loads VALUES ('${h}', 1, fromUnixTimestamp64Milli(${observedAt - 60_000}, 'UTC')),
          ('${h}', 2, fromUnixTimestamp64Milli(${observedAt + 60_000}, 'UTC'))`,
        `INSERT INTO transcripts.resets VALUES ('${h}', 'reset-then-usage', 'a.jsonl', 2, NULL),
          ('${h}', 'reset', 'b.jsonl', 2, NULL), ('${h}', 'usage', 'c.jsonl', 2, 'usage'),
          ('${h}', 'committed', 'd.jsonl', 1, NULL)`,
        `INSERT INTO transcripts.resets VALUES ('${h}', 'reset-then-usage', 'a.jsonl', 2, 'usage')`,
        `${sql} FORMAT TSV`,
        `SELECT '${between}' FORMAT TSV`,
        `${withFinal(sql)} FORMAT TSV`,
      ],
      keyParams(keys)
    );
    expect(run.err).toBe("");
    expect(run.ok).toBe(true);
    const [plain = "", final = ""] = run.out.trim().split(`\n${between}\n`);
    expect(plain.split("\n")).toEqual([`${h}\treset\treset`, `${h}\treset-then-usage\treset`]);
    // FINAL keeps only the usage row the batch wrote last, and so hides the full reset.
    expect(final.split("\n")).toEqual([`${h}\treset\treset`]);
  }
);

const storeObservedAt = 1_900_000_000_000;

type SessionRow = { host: string; sessionId: string; reason: string };

storeTest(
  "the session check takes a late commit before the cut as the cut's, and refuses each reset and change of a batch the cut did not commit",
  async () => {
    const at = (offset: number) =>
      `fromUnixTimestamp64Milli(toInt64(${storeObservedAt + offset}), 'UTC')`;
    const row = (...values: (string | number)[]) =>
      `(${values.map((v) => (typeof v === "number" ? String(v) : v === "NULL" || v.startsWith("from") ? v : quote(v))).join(", ")})`;
    // box-1 committed batch 1 early and batch 2 a millisecond before the cut, after any first look;
    // batch 3 commits after the cut and batch 4 not at all. box-2 committed its batch 3 early.
    const relations = {
      "transcripts.loads": inline("host String, batch Int32, loaded_at DateTime64(3, 'UTC')", [
        row("box-1", 1, at(-600_000)),
        row("box-1", 2, at(-1)),
        row("box-1", 3, at(1)),
        row("box-2", 3, at(-600_000)),
      ]),
      "transcripts.resets": inline(
        "host String, batch Int32, session_id String, scope Nullable(String)",
        [
          row("box-1", 1, "early-reset", "NULL"),
          row("box-1", 2, "late-reset", "NULL"),
          row("box-1", 3, "after-reset", "NULL"),
          row("box-1", 3, "usage", "usage"),
          row("box-1", 4, "open-reset", "NULL"),
          row("box-2", 3, "other-host", "NULL"),
        ]
      ),
      "transcripts.tool_calls": inline(
        "host String, session_id String, batch Int32, started_at Nullable(DateTime64(3, 'UTC'))",
        [
          row("box-1", "late-call", 2, at(-10)),
          row("box-1", "after-call", 3, at(-10)),
          row("box-1", "future-call", 3, at(5)),
          row("box-1", "nostart-call", 4, "NULL"),
        ]
      ),
      "transcripts.sessions": inline("host String, session_id String, batch Int32", [
        row("box-1", "late-row", 2),
        row("box-1", "after-row", 3),
        row("box-1", "open-row", 4),
      ]),
    };
    const keys: [string, string][] = [
      ["box-1", "early-reset"],
      ["box-1", "late-reset"],
      ["box-1", "after-reset"],
      ["box-1", "usage"],
      ["box-1", "open-reset"],
      ["box-2", "other-host"],
      ["box-1", "late-call"],
      ["box-1", "after-call"],
      ["box-1", "future-call"],
      ["box-1", "nostart-call"],
      ["box-1", "late-row"],
      ["box-1", "after-row"],
      ["box-1", "open-row"],
    ];
    const refused = (await runOn(
      cutSessionsSql({ toolCalls: true, sessionsLatest: true }),
      relations,
      {
        hosts: keys.map(([host]) => host),
        sessions: keys.map(([, session]) => session),
        storeObservedAt,
      }
    )) as SessionRow[];
    expect(
      refused.map(({ host, sessionId, reason }) => `${host} ${sessionId} ${reason}`).sort()
    ).toEqual([
      "box-1 after-call unproven_call",
      "box-1 after-reset reset",
      "box-1 after-row newer_session_row",
      "box-1 nostart-call unproven_call",
      "box-1 open-reset reset",
      "box-1 open-row newer_session_row",
    ]);
  }
);
