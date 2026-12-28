import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { queries } from "./queries";
import { type BoundParameters, type Recording, recordSql, replaySql } from "./sql-workload";
import type { Param, Params } from "./store";

type Answer = { rows: Record<string, unknown>[]; rowsRead: number; bytesRead: number };

const recordingFile = new URL("./testdata/query-reads.json", import.meta.url);
const clickhouse = process.env.ACTIVITY_CLICKHOUSE;
const recorder =
  clickhouse === undefined
    ? undefined
    : recordSql((sql, params) => readLocal(clickhouse, sql, params));
const store = recorder ?? replaySql((await Bun.file(recordingFile).json()) as Recording[]);

function readLocal(binary: string, sql: string, params: BoundParameters) {
  const scratch = mkdtempSync(join(tmpdir(), "activity-query-reads-"));
  try {
    const run = Bun.spawnSync(
      [
        binary,
        "local",
        "--output-format",
        "JSON",
        "--output_format_json_quote_64bit_integers",
        "0",
        "--optimize_on_insert",
        "0",
        ...params.map(([name, value]) => `--param_${name}=${value}`),
        "--query",
        sql,
      ],
      { cwd: scratch, stdout: "pipe", stderr: "pipe", timeout: 60_000 }
    );
    if (!run.success) throw new Error(`clickhouse local failed: ${run.stderr.toString()}`);
    const { data, statistics } = JSON.parse(run.stdout.toString());
    const answer: Answer = {
      rows: data,
      rowsRead: statistics.rows_read,
      bytesRead: statistics.bytes_read,
    };
    return `${JSON.stringify(answer)}\n`;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

afterAll(async () => {
  if (recorder === undefined || process.env.ACTIVITY_RECORD_SYNTHETIC_SQL !== "1") return;
  await Bun.write(recordingFile, `${JSON.stringify(recorder.recordings(), null, 2)}\n`);
  const formatted = Bun.spawnSync(
    ["bunx", "@biomejs/biome@2.5.15", "format", "--write", recordingFile.pathname],
    { stdout: "pipe", stderr: "pipe" }
  );
  if (!formatted.success)
    throw new Error(`Biome could not format the recording: ${formatted.stderr.toString()}`);
});

const text = (value: Param): string =>
  typeof value === "number"
    ? String(value)
    : typeof value === "string"
      ? value
      : `[${value.map((item) => (typeof item === "string" ? `'${item}'` : text(item))).join(",")}]`;

async function measure(setup: readonly string[], sql: string, params: Params): Promise<Answer> {
  const bound = Object.entries(params).map(([name, value]): [string, string] => [
    name,
    text(value),
  ]);
  return JSON.parse(await store.read([...setup, sql].join(";\n"), bound));
}

const columns = {
  "events.session_state_sets": [
    "host LowCardinality(String), session_id String, outcome LowCardinality(String), cut_loads Int64",
    "cut_inval Int64, epoch UInt32, classifier LowCardinality(String), version UInt64",
    "intervals Array(Tuple(state LowCardinality(String), started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'), clock LowCardinality(String), counted UInt8))",
  ],
  "events.session_intervals_epochs": ["epoch UInt32, classifier String, at DateTime64(3, 'UTC')"],
  "events.session_intervals_cuts": [
    "taken_at DateTime64(3, 'UTC'), cut_loads Int64, cut_inval Int64",
  ],
  "events.session_batches": ["host LowCardinality(String), batch Int32, session_id String"],
  "events.session_invalidations": [
    "at DateTime64(3, 'UTC'), host LowCardinality(String), session_id String",
  ],
  "events.issue_sessions": [
    "issue_key String, host LowCardinality(String), session_id String",
    "started_at DateTime64(9, 'UTC'), ended_at Nullable(DateTime64(9, 'UTC')), version UInt64, is_deleted UInt8",
  ],
  "transcripts.loads": ["host LowCardinality(String), batch Int32, loaded_at DateTime64(3, 'UTC')"],
  "transcripts.load_starts": [
    "host LowCardinality(String), batch Int32, started_at DateTime64(3, 'UTC')",
  ],
  "transcripts.resets": [
    "host LowCardinality(String), batch Int32, session_id String, raw_file String, scope LowCardinality(Nullable(String))",
  ],
  "transcripts.sessions": [
    "session_id String, host LowCardinality(String), started_at Nullable(DateTime64(3, 'UTC'))",
    "ended_at Nullable(DateTime64(3, 'UTC')), batch Int32",
  ],
  "transcripts.messages": [
    "session_id String, host LowCardinality(String), seq Int64, ts Nullable(DateTime64(3, 'UTC'))",
    "role LowCardinality(String), kind LowCardinality(String), batch Int32",
  ],
  "transcripts.calls": [
    "session_id String, host LowCardinality(String), started_at Nullable(DateTime64(3, 'UTC')), batch Int32",
  ],
};
type Table = keyof typeof columns;
const engines: Record<Table, string> = {
  "events.session_state_sets": "ReplacingMergeTree(version) ORDER BY (host, session_id, outcome)",
  "events.session_intervals_epochs": "MergeTree ORDER BY epoch",
  "events.session_intervals_cuts": "MergeTree ORDER BY taken_at",
  "events.session_batches": "ReplacingMergeTree ORDER BY (host, batch, session_id)",
  "events.session_invalidations": "MergeTree ORDER BY (host, session_id)",
  "events.issue_sessions": "ReplacingMergeTree(version) ORDER BY (issue_key, host, session_id)",
  "transcripts.loads": "ReplacingMergeTree ORDER BY (host, batch)",
  "transcripts.load_starts": "MergeTree ORDER BY (host, batch)",
  "transcripts.resets": "ReplacingMergeTree ORDER BY (host, batch, session_id, raw_file)",
  "transcripts.sessions": "ReplacingMergeTree ORDER BY (session_id, host)",
  "transcripts.messages": "MergeTree ORDER BY (kind, session_id, host, seq)",
  "transcripts.calls": "MergeTree ORDER BY (session_id, host)",
};
const blockNumbered: Partial<Record<Table, true>> = {
  "transcripts.loads": true,
  "events.session_invalidations": true,
};

function fixture(rows: Partial<Record<Table, readonly string[]>>) {
  const tables = Object.keys(columns) as Table[];
  return [
    "CREATE DATABASE events",
    "CREATE DATABASE transcripts",
    ...tables.map(
      (table) =>
        `CREATE TABLE ${table} (${columns[table].join(", ")}) ENGINE = ${engines[table]}
  SETTINGS index_granularity = 1, min_bytes_for_wide_part = 0${blockNumbered[table] ? ", enable_block_number_column = 1" : ""}`
    ),
    "SYSTEM STOP MERGES",
    ...tables.flatMap((table) =>
      (rows[table] ?? []).map((values) => `INSERT INTO ${table} ${values}`)
    ),
  ];
}

const at = 1_900_000_020_000;
const minute = 60_000;
const window = { from: at, to: at + 60 * minute, observedAt: at + 61 * minute };
const host = "fixture-host";
const sessionId = "fixture-session";
const named = { hosts: [host], sessions: [sessionId] };
const time = (ms: number) => `fromUnixTimestamp64Milli(${ms}, 'UTC')`;
const added = 40;

const newest = `VALUES ('${host}', '${sessionId}', 'ok', 50, 0, 7, 'fixture', 9,
  [('model', ${time(at + 10 * minute)}, ${time(at + 20 * minute)}, 'whole', 1)])`;
const olderIntervals = 1_000;
const olderVersions = `SELECT '${host}', '${sessionId}', 'ok', 50, 0, 7, 'fixture', number + 1,
  arrayMap(i -> ('model', ${time(at)} + toIntervalMillisecond(i), ${time(at + 1)} + toIntervalMillisecond(i), 'whole', 1), range(${olderIntervals}))
  FROM numbers(4)`;
const classified = {
  "events.session_intervals_epochs": [`VALUES (7, 'fixture', ${time(at - 10 * minute)})`],
  "events.session_intervals_cuts": [`VALUES (${time(at + 30 * minute)}, 100, 100)`],
  "events.session_state_sets": [newest],
  "transcripts.loads": [`VALUES ('${host}', 1, ${time(at + 30 * minute)})`],
  "events.session_batches": [`VALUES ('${host}', 1, '${sessionId}')`],
  "events.issue_sessions": [
    `VALUES ('DEMO-1', '${host}', '${sessionId}', ${time(at + 5 * minute)}, ${time(at + 50 * minute)}, 1, 0)`,
  ],
  "transcripts.sessions": [
    `VALUES ('${sessionId}', '${host}', ${time(at + 5 * minute)}, ${time(at + 50 * minute)}, 1)`,
  ],
};
const newestInterval = {
  host,
  sessionId,
  from: at + 10 * minute,
  to: at + 20 * minute,
  state: "model",
  classifier: "fixture",
  revision: "9",
  classifiedFrom: at + 10 * minute,
  classifiedTo: at + 20 * minute,
};
const boundsAndCountedFlagBytes = 8 + 8 + 1;

test.each([
  ["intervals", queries.intervals, named, [newestInterval]],
  [
    "previousIntervals",
    queries.previousIntervals,
    { ...named, revisions: ["9"] },
    [newestInterval],
  ],
  [
    "recoverableWork",
    queries.recoverableWork,
    { ...named, revisions: [""] },
    [{ ...newestInterval, completeThrough: at + 30 * minute }],
  ],
] as const)(
  "%s reads the interval array of one stored version of each session, not those of its older versions",
  async (_, sql, keys, expected) => {
    const params = { ...window, ...keys };
    const one = await measure(fixture(classified), sql, params);
    const five = await measure(
      fixture({ ...classified, "events.session_state_sets": [olderVersions, newest] }),
      sql,
      params
    );
    expect(one.rows).toEqual([...expected]);
    expect(five.rows).toEqual([...expected]);
    expect(five.bytesRead - one.bytesRead).toBeLessThan(olderIntervals * boundsAndCountedFlagBytes);
  }
);

const revision = { host, sessionId, revision: "9" };
test.each([
  [
    "selectedIntervalRevisions",
    queries.selectedIntervalRevisions,
    named,
    [{ ...revision, certified: 1, refused: 0 }],
  ],
  [
    "memberRangeIntervalRevisions",
    queries.memberRangeIntervalRevisions,
    {
      lowHost: host,
      lowSession: sessionId,
      highHost: host,
      highSession: sessionId,
      issueKeys: [],
    },
    [{ ...revision, certified: 1, refused: 0 }],
  ],
  [
    "recoverableWork",
    queries.recoverableWork,
    { ...named, revisions: [""] },
    [{ ...newestInterval, completeThrough: at + 30 * minute }],
  ],
  [
    "recoverableWorkProofs",
    queries.recoverableWorkProofs,
    { ...named, revisions: [""] },
    [{ ...revision, completeThrough: at + 30 * minute }],
  ],
] as const)(
  "%s scans the batches of the named sessions' hosts once",
  async (_, sql, keys, expected) => {
    const params = { ...window, ...keys };
    const before = await measure(fixture(classified), sql, params);
    const after = await measure(
      fixture({
        ...classified,
        "events.session_batches": [
          ...classified["events.session_batches"],
          `SELECT '${host}', number + 2, concat('other-', toString(number)) FROM numbers(${added})`,
        ],
      }),
      sql,
      params
    );
    expect(before.rows).toEqual([...expected]);
    expect(after.rows).toEqual([...expected]);
    expect(after.rowsRead - before.rowsRead).toBeGreaterThanOrEqual(added);
    expect(after.rowsRead - before.rowsRead).toBeLessThan(2 * added);
  }
);

const messages = `VALUES
  ('${sessionId}', '${host}', 1, ${time(at + minute)}, 'assistant', 'assistant', 1),
  ('${sessionId}', '${host}', 2, ${time(at + 2 * minute)}, 'compaction', 'system', 1),
  ('${sessionId}', '${host}', 3, ${time(at + 3 * minute)}, 'system', 'system', 1),
  ('${sessionId}', '${host}', 4, ${time(at + 4 * minute)}, 'user', 'user', 1)`;
const activityFixture = { ...classified, "transcripts.messages": [messages] };

test("the activity read counts a session's assistant messages and compactions, not its other system or user messages", async () => {
  const { rows } = await measure(fixture(activityFixture), queries.activity, {
    ...window,
    ...named,
  });
  expect(rows).toEqual([
    { host, sessionId, at: at + minute, count: 1 },
    { host, sessionId, at: at + 2 * minute, count: 1 },
  ]);
});

test("the activity read skips a session's messages of other kinds by the store's key", async () => {
  const params = { ...window, ...named };
  const before = await measure(fixture(activityFixture), queries.activity, params);
  const after = await measure(
    fixture({
      ...activityFixture,
      "transcripts.messages": [
        messages,
        `SELECT '${sessionId}', '${host}', number + 10, ${time(at + 5 * minute)} + toIntervalSecond(number),
          if(number % 2 = 0, 'user', 'tool_result') AS kind, kind, 1 FROM numbers(${added})`,
      ],
    }),
    queries.activity,
    params
  );
  expect(after.rows).toEqual(before.rows);
  expect(after.rowsRead).toBe(before.rowsRead);
});

const compaction = `VALUES ('${sessionId}', '${host}', 7, ${time(at + 20 * minute)}, 'compaction', 'system', 1)`;
const compactionFixture = { ...classified, "transcripts.messages": [compaction] };
const compactionParams = { ...window, ...named, issueKeys: [] };
const marks = (rows: Answer["rows"]) =>
  rows.map(({ issueKey, at, host, sessionId }) => ({ issueKey, at, host, sessionId }));

test("the compactions of named sessions skip other sessions' compactions by the store's key", async () => {
  const before = await measure(fixture(compactionFixture), queries.compactions, compactionParams);
  const after = await measure(
    fixture({
      ...compactionFixture,
      "transcripts.messages": [
        compaction,
        `SELECT concat('other-', toString(number)), '${host}', 7, ${time(at + 20 * minute)}, 'compaction', 'system', 1
          FROM numbers(${added})`,
      ],
    }),
    queries.compactions,
    compactionParams
  );
  expect(marks(before.rows)).toEqual([
    { issueKey: "DEMO-1", at: at + 20 * minute, host, sessionId },
  ]);
  expect(after.rows).toEqual(before.rows);
  expect(after.rowsRead).toBe(before.rowsRead);
});

test("the compactions of named sessions read each of their issue links once", async () => {
  const before = await measure(fixture(compactionFixture), queries.compactions, compactionParams);
  const after = await measure(
    fixture({
      ...compactionFixture,
      "events.issue_sessions": [
        ...classified["events.issue_sessions"],
        `SELECT concat('DEMO-', toString(number + 2)), '${host}', '${sessionId}', ${time(at + 5 * minute)},
          ${time(at + 50 * minute)}, 1, 0 FROM numbers(${added})`,
      ],
    }),
    queries.compactions,
    compactionParams
  );
  expect(marks(after.rows).map(({ issueKey }) => issueKey)).toEqual(
    Array.from({ length: added + 1 }, (_, i) => `DEMO-${i + 1}`).sort()
  );
  expect(after.rowsRead - before.rowsRead).toBeGreaterThanOrEqual(added);
  expect(after.rowsRead - before.rowsRead).toBeLessThan(2 * added);
});

test("the coverage read reads no issue link of its own", async () => {
  const params = { observedAt: window.observedAt, linkHosts: [host] };
  const before = await measure(fixture(classified), queries.coverage, params);
  const after = await measure(
    fixture({
      ...classified,
      "events.issue_sessions": [
        ...classified["events.issue_sessions"],
        `SELECT 'DEMO-3', 'link-only-host', concat('other-', toString(number)), ${time(at + 5 * minute)},
          ${time(at + 50 * minute)}, 1, 0 FROM numbers(${added})`,
      ],
    }),
    queries.coverage,
    params
  );
  expect(before.rows).toEqual([
    {
      host,
      loaded: at + 30 * minute,
      classified: at + 30 * minute,
      heldSince: null,
      aboveCut: 0,
      invalidations: 0,
    },
  ]);
  expect(after.rows).toEqual(before.rows);
  expect(after.rowsRead).toBe(before.rowsRead);
});
