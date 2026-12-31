import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { experimentMembershipQuery } from "./experiments";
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
        "--path",
        scratch,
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

function fixture(
  rows: Partial<Record<Table, readonly string[]>>,
  engineOf: Partial<Record<Table, string>> = {},
  columnsOf: Partial<Record<Table, readonly string[]>> = {}
) {
  const tables = Object.keys(columns) as Table[];
  return [
    "CREATE DATABASE events",
    "CREATE DATABASE transcripts",
    ...tables.map(
      (table) =>
        `CREATE TABLE ${table} (${(columnsOf[table] ?? columns[table]).join(", ")}) ENGINE = ${engineOf[table] ?? engines[table]}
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

const cut = window.observedAt;
const sessionRows = {
  100: { loadedAt: at + 10 * minute, startedAt: at + 5 * minute, endedAt: at + 20 * minute },
  102: { loadedAt: at + 45 * minute, startedAt: at + 5 * minute, endedAt: at + 40 * minute },
  105: { loadedAt: cut + minute, startedAt: at + 5 * minute, endedAt: at + 70 * minute },
} as const;
type Batch = keyof typeof sessionRows;
const batchesOf = (rows: readonly Batch[], named: readonly Batch[] = rows) => ({
  "transcripts.loads": [
    `VALUES ${(Object.keys(sessionRows) as `${Batch}`[])
      .map((batch) => `('${host}', ${batch}, ${time(sessionRows[batch].loadedAt)})`)
      .join(", ")}`,
  ],
  "events.session_batches": named.map((batch) => `VALUES ('${host}', ${batch}, '${sessionId}')`),
  "transcripts.sessions": rows.map(
    (batch) =>
      `VALUES ('${sessionId}', '${host}', ${time(sessionRows[batch].startedAt)}, ${time(sessionRows[batch].endedAt)}, ${batch})`
  ),
  "events.issue_sessions": [
    `VALUES ('DEMO-1', '${host}', '${sessionId}', ${time(at + 5 * minute)}, ${time(at + 50 * minute)}, 1, 0)`,
  ],
});
const replacing = "ReplacingMergeTree(batch) ORDER BY (session_id, host)";
const batch100Apart =
  "ReplacingMergeTree(batch) PARTITION BY batch > 100 ORDER BY (session_id, host)";
const merged = (setup: string[], partition = "") => [
  ...setup,
  "SYSTEM START MERGES transcripts.sessions",
  `OPTIMIZE TABLE transcripts.sessions${partition} FINAL`,
];
const atCut = {
  control: fixture(batchesOf([100, 102, 105]), { "transcripts.sessions": replacing }),
  replaced: merged(fixture(batchesOf([102, 105]), { "transcripts.sessions": replacing })),
  partial: merged(
    fixture(batchesOf([100, 102, 105]), { "transcripts.sessions": batch100Apart }),
    " PARTITION 1"
  ),
  firstAfterCut: fixture(batchesOf([105]), { "transcripts.sessions": replacing }),
  resetOnly: fixture(batchesOf([], [102]), { "transcripts.sessions": replacing }),
};
const spanParams = { ...window, ...named };

test("with no merge after the cut, a session's span is its row at the cut, and it is exact", async () => {
  const { rows } = await measure(atCut.control, queries.transcriptSpans, spanParams);
  expect(rows).toEqual([
    {
      host,
      sessionId,
      from: sessionRows[102].startedAt,
      to: sessionRows[102].endedAt,
      state: "exact",
    },
  ]);
});

test("a merge after the cut that left an older committed row gives the newest row clipped to the cut, approximate, not the older row", async () => {
  const { rows } = await measure(atCut.partial, queries.transcriptSpans, spanParams);
  expect(rows).toEqual([
    {
      host,
      sessionId,
      from: Math.min(sessionRows[105].startedAt, cut),
      to: Math.min(sessionRows[105].endedAt, cut),
      state: "approximate",
    },
  ]);
  expect(rows[0]?.to).not.toBe(sessionRows[100].endedAt);
});

test("a merge after the cut that left no committed row makes the session replaced, with no span", async () => {
  const { rows } = await measure(atCut.replaced, queries.transcriptSpans, spanParams);
  expect(rows).toEqual([{ host, sessionId, from: null, to: null, state: "replaced" }]);
});

test("a session a committed batch names with no session row is rowless, with no span", async () => {
  const { rows } = await measure(atCut.resetOnly, queries.transcriptSpans, spanParams);
  expect(rows).toEqual([{ host, sessionId, from: null, to: null, state: "rowless" }]);
});

test("a session whose first row loaded after the cut has no span and is not unknown", async () => {
  const { rows } = await measure(atCut.firstAfterCut, queries.transcriptSpans, spanParams);
  expect(rows).toEqual([]);
});

test("batch zero can prove a session exists or name it when it has no row", async () => {
  const rowless = `${sessionId}-rowless`;
  const setup = fixture({
    "transcripts.loads": [`VALUES ('${host}', 0, ${time(at + minute)})`],
    "events.session_batches": [
      `VALUES ('${host}', 0, '${sessionId}'), ('${host}', 0, '${rowless}')`,
    ],
    "transcripts.sessions": [
      `VALUES ('${sessionId}', '${host}', ${time(at + 5 * minute)}, ${time(at + 20 * minute)}, 0)`,
    ],
  });
  const { rows } = await measure(setup, queries.transcriptSpans, {
    ...window,
    hosts: [host, host],
    sessions: [sessionId, rowless],
  });
  expect(rows).toEqual([
    { host, sessionId, from: at + 5 * minute, to: at + 20 * minute, state: "exact" },
    { host, sessionId: rowless, from: null, to: null, state: "rowless" },
  ]);
});

test("an approximate span retains its note when the newest row has a null endpoint", async () => {
  const setup = fixture({
    ...batchesOf([100, 105], [100, 102, 105]),
    "transcripts.sessions": [
      `VALUES ('${sessionId}', '${host}', ${time(at + 5 * minute)}, ${time(at + 20 * minute)}, 100)`,
      `VALUES ('${sessionId}', '${host}', ${time(at + 5 * minute)}, NULL, 105)`,
    ],
  });
  const { rows } = await measure(setup, queries.transcriptSpans, spanParams);
  expect(rows).toEqual([{ host, sessionId, from: null, to: null, state: "approximate" }]);
});

test.each([
  ["control", "exact"],
  ["partial", "approximate"],
  ["replaced", "replaced"],
  ["resetOnly", "rowless"],
] as const)("the visible sessions read gives the %s case as %s", async (fixtureName, state) => {
  const { rows } = await measure(atCut[fixtureName], queries.visibleSessions, {
    ...named,
    observedAt: cut,
  });
  expect(rows).toEqual([{ host, sessionId, state }]);
});

test("the visible sessions read shows no session whose first row loaded after the cut", async () => {
  const { rows } = await measure(atCut.firstAfterCut, queries.visibleSessions, {
    ...named,
    observedAt: cut,
  });
  expect(rows).toEqual([]);
});

test("a read of named sessions and a read of every member give the same spans at one cut, states included", async () => {
  for (const setup of [atCut.control, atCut.partial, atCut.replaced, atCut.resetOnly]) {
    const keyed = await measure(setup, queries.transcriptSpans, spanParams);
    const all = await measure(setup, queries.allTranscriptSpans, { ...window, issueKeys: [] });
    expect(all.rows).toEqual(keyed.rows);
  }
});

const trials = { host, root: "/fixture-root" };
const trialRow = (batch: Batch, cwd: string) =>
  `(session_id, host, started_at, ended_at, batch, cwd) VALUES ('${sessionId}', '${host}', ${time(sessionRows[batch].startedAt)}, ${time(sessionRows[batch].endedAt)}, ${batch}, '${cwd}')`;
const trialStore = (cwdOf: Partial<Record<Batch, string>>, partial = false) =>
  fixture(
    {
      ...batchesOf(partial ? [100, 102, 105] : [102, 105]),
      "transcripts.sessions": (Object.entries(cwdOf) as [`${Batch}`, string][]).map(
        ([batch, cwd]) => trialRow(Number(batch) as Batch, cwd)
      ),
    },
    { "transcripts.sessions": partial ? batch100Apart : replacing },
    {
      "transcripts.sessions": [
        ...columns["transcripts.sessions"],
        "title Nullable(String), role LowCardinality(Nullable(String)), path Nullable(String), cwd Nullable(String)",
      ],
    }
  );

test("control: a row of a batch the cut did not commit adds no experiment member, and a committed row does", async () => {
  const { sql, params } = experimentMembershipQuery(
    { ...window, previous: null, sessions: [{ host, sessionId }] },
    trials
  );
  const later = await measure(
    trialStore({ 102: "/fixture-elsewhere", 105: "/fixture-root/trial-1" }),
    sql,
    params
  );
  expect(later.rows).toEqual([]);
  const committed = await measure(
    trialStore({ 102: "/fixture-root/trial-1", 105: "/fixture-elsewhere" }),
    sql,
    params
  );
  expect(committed.rows).toMatchObject([
    { experimentId: "trial-1", host, sessionId, evidence: "trial_folder", state: "exact" },
  ]);
});

test("Experiment membership labels the older committed row after a partial merge", async () => {
  const { sql, params } = experimentMembershipQuery(
    { ...window, previous: null, sessions: [{ host, sessionId }] },
    trials
  );
  const { rows } = await measure(
    merged(
      trialStore(
        {
          100: "/fixture-root/older-trial",
          102: "/fixture-root/at-cut-trial",
          105: "/fixture-root/later-trial",
        },
        true
      ),
      " PARTITION 1"
    ),
    sql,
    params
  );
  expect(rows).toMatchObject([
    {
      experimentId: "older-trial",
      host,
      sessionId,
      endedAt: sessionRows[100].endedAt,
      state: "approximate",
    },
  ]);
});
