import assert from "node:assert/strict";
import { type BoundParameters, recordSql, replaySql } from "../../sources/sql-workload";
import { host, type ReadSql, recordingsFile, runFleetSqlWorkload } from "./sql-workload";

const quote = (text: string) => `'${text.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
const time = (ms: number) => `fromUnixTimestamp64Milli(${ms}, 'UTC')`;
const path = (id: string) => `/native/${id}.jsonl`;
const stamp = "Nullable(DateTime64(3, 'UTC'))";
const table = (schema: string, rows: (string | number)[][]) =>
  `(SELECT * FROM values(${quote(schema)}, ${rows.map((row) => `(${row.join(",")})`).join(",")}))`;
const box = quote(host);

function session(
  id: string,
  parent: string | null,
  started: number,
  ended: number,
  batch: number,
  { title = id as string | null, role = null as string | null } = {}
) {
  return [
    box,
    quote(id),
    quote(path(id)),
    "'omp'",
    "NULL",
    title === null ? "NULL" : quote(title),
    role === null ? "NULL" : quote(role),
    parent === null ? "NULL" : quote(parent),
    time(started),
    time(ended),
    3,
    batch,
  ];
}

function message(id: string, at: number, kind: string, role: string, line: number, batch = 1) {
  return [box, quote(id), quote(path(id)), time(at), quote(kind), quote(role), line, line, batch];
}

function usage(id: string, response: string, at: number, line: number, usd: number, batch = 1) {
  return [
    box,
    quote(id),
    quote(path(id)),
    time(at),
    "'assistant'",
    quote(response),
    "'provider'",
    usd,
    line,
    line,
    batch,
  ];
}

function call(
  id: string,
  start: number,
  end: number,
  argument: string,
  line: number,
  rev = 1,
  batch = 1
) {
  return [
    box,
    "'session'",
    quote(path("session")),
    quote(id),
    "'read'",
    time(start),
    time(end),
    quote(JSON.stringify({ path: argument })),
    line,
    line + 1,
    rev,
    batch,
  ];
}

function reset(id: string, batch: number, scope: string | null) {
  return [box, batch, quote(id), quote(path(id)), scope === null ? "NULL" : quote(scope)];
}

const newestMessage = message("session", 15100, "user", "user", 14);

const tables: Record<string, string> = {
  "transcripts.sessions": table(
    `host String, session_id String, path String, format String, machine Nullable(String), title Nullable(String), role Nullable(String), parent_session Nullable(String), started_at ${stamp}, ended_at ${stamp}, n_lines Int64, batch Int32`,
    [
      session("ancestor", null, 1000, 15000, 0),
      session("session", "ancestor", 2000, 15000, 1),
      session("attributed", null, 2000, 15000, 1),
      session("child", "session", 11000, 13000, 1),
      session("grandchild", "child", 12000, 14000, 0),
      session("old-child", "session", 2000, 9000, 1),
      session("late-grandchild", "old-child", 11000, 13000, 1, { title: null, role: "Helper" }),
      session("stale-row", "session", 2000, 9000, 1),
      session("not-yet", "session", 12000, 19500, 2),
      session("right-edge", null, 2000, 20000, 1),
    ]
  ),
  "events.session_batches": table("host String, batch Int32, session_id String", [
    [box, 0, "'ancestor'"],
    [box, 0, "'session'"],
    [box, 1, "'session'"],
    [box, 1, "'attributed'"],
    [box, 1, "'child'"],
    [box, 0, "'grandchild'"],
    [box, 1, "'old-child'"],
    [box, 1, "'late-grandchild'"],
    [box, 1, "'stale-row'"],
    [box, 2, "'not-yet'"],
  ]),
  "transcripts.loads": table("host String, batch Int32, loaded_at DateTime64(3, 'UTC')", [
    [box, 0, time(5000)],
    [box, 1, time(20000)],
    [box, 2, time(21000)],
  ]),
  "transcripts.load_starts": table("host String, batch Int32, started_at DateTime64(3, 'UTC')", [
    [box, 0, time(4000)],
    [box, 1, time(19000)],
    [box, 2, time(20500)],
  ]),
  "transcripts.resets": table(
    "host String, batch Int32, session_id String, raw_file String, scope Nullable(String)",
    // The grandchild's prices are imported again with no change to its session row.
    [reset("session", 1, null), reset("grandchild", 1, "usage"), reset("old-child", 1, "usage")]
  ),
  "transcripts.messages": table(
    `host String, session_id String, raw_file String, ts ${stamp}, kind String, role String, raw_line Int64, seq Int64, batch Int32`,
    [
      message("session", 1000, "system", "custom:xdev-mount-notice", 1),
      message("session", 4000, "assistant", "assistant", 2),
      message("session", 3900, "user", "user", 3),
      newestMessage,
      message("session", 19999, "assistant", "assistant", 17, 2),
      message("attributed", 2000, "system", "custom:xdev-mount-notice", 1),
      message("attributed", 2500, "user", "user:agent", 2),
      message("attributed", 2600, "assistant", "assistant", 3),
      message("child", 12500, "thinking", "assistant", 2),
      // Older than the old child's price-only reset, which leaves records current.
      message("old-child", 3000, "user", "user:agent", 2, 0),
    ]
  ),
  "transcripts.usage": table(
    `host String, session_id String, raw_file String, ts ${stamp}, role String, response_id Nullable(String), response_id_kind Nullable(String), cost_usd Nullable(Float64), raw_line Int64, seq Int64, batch Int32`,
    [
      usage("session", "A", 12001, 11, 0.25),
      usage("session", "A", 12001, 12, 0.25),
      usage("session", "B", 12001, 13, 0.125),
      usage("session", "C", 12002, 14, 0),
      usage("session", "D", 20000, 15, 1),
      usage("session", "E", 12002, 16, 9, 2),
      usage("session", "F", 12003, 4, 5, 0),
      usage("child", "G", 13000, 2, 1),
      usage("grandchild", "H", 14000, 2, 2, 0),
      usage("grandchild", "H", 14000, 2, 3, 1),
      usage("late-grandchild", "I", 12500, 2, 4),
      usage("ancestor", "J", 11000, 2, 0.5, 0),
      // Records written after the session's newest row, which ends before the window.
      usage("stale-row", "K", 13500, 40, 2),
    ]
  ),
  "transcripts.tool_calls": table(
    `host String, session_id String, raw_file String, call_id String, tool Nullable(String), started_at ${stamp}, ended_at ${stamp}, command Nullable(String), raw_line Nullable(Int64), result_line Nullable(Int64), rev Int64, batch Int32`,
    [
      call("before", 9000, 9001, "a", 5),
      call("prior", 10000, 10001, "a", 7),
      call("different", 13000, 13001, "b", 9),
      call("opening", 4000, 4001, "z", 2),
      call("latest", 14000, 14001, "a", 11),
      call("latest", 14000, 15000, "a", 11, 2),
      call("future", 16000, 16001, "a", 13, 1, 2),
      call("before-reset", 14500, 14600, "a", 20, 1, 0),
    ]
  ),
};

const localFunctions = new Set(
  `and argMax argMin argMinIf argMaxIf arrayJoin arrayZip as assumeNotNull any cityHash64 coalesce count
   countIf empty from fromUnixTimestamp64Milli if ifNull in intDiv isFinite join JSONExtractKeys
   greatest JSONType length max maxIf minIf multiIf notEmpty nullIf on or select sum toInt64 toString
   toUnixTimestamp64Milli trimBoth tuple where`
    .toLowerCase()
    .split(/\s+/)
);
const relationEnd = /^(?:\s+AS\s+\w+)?\s*(?:$|\)|(?:WHERE|JOIN|LEFT|INNER|ON|GROUP|UNION)\b)/i;
const word = "'[\\w./-]+'";
const array = (item: string) => `\\[(?:${item}(?:,${item})*)?\\]`;
const parameterTypes: Record<string, RegExp> = {
  Int64: /^-?\d+$/,
  "Array(String)": new RegExp(`^${array(word)}$`),
  "Array(Array(String))": new RegExp(`^${array(array(word))}$`),
};
const joinSettings = "SETTINGS join_use_nulls = 1";

export function fixtureQuery(sql: string, params: BoundParameters): string {
  const parameter = /\{(\w+):([^}]+)\}/g;
  const trimmed = sql.trimEnd();
  const select = trimmed.endsWith(`\n${joinSettings}`)
    ? trimmed.slice(0, -joinSettings.length)
    : sql;
  const masked = select.replace(/'(?:\\.|''|[^'\\])*'|--[^\n]*|\{\w+:[^}]+\}/g, (value) =>
    (value.startsWith("{") ? "?" : "").padEnd(value.length)
  );
  assert(/^\s*(?:SELECT|WITH)\b/i.test(masked), "Expected a synthetic fixture SELECT");
  assert(
    !/[;'"#`{}]|\/\*|\b(?:SETTINGS|FORMAT|INTO)\s+\w+/i.test(masked),
    "Unsupported synthetic fixture SQL"
  );
  assert(!/\bIN\b\s*[^\s(?]/i.test(masked), "Unexpected synthetic fixture IN operand");
  for (const [, functionName] of masked.matchAll(/\b(\w+)\s*\(/g)) {
    assert(
      functionName && localFunctions.has(functionName.toLowerCase()),
      `Unexpected synthetic fixture function: ${functionName}`
    );
  }

  const ctes = new Map<string, string>();
  const edits: { start: number; end: number; replacement: string }[] = [];
  for (const declaration of masked.matchAll(/\b(\w+)\s+AS\s*\(\s*(?:SELECT|WITH)\b/gi)) {
    const name = declaration[1];
    assert(name);
    const replacement = `activity_fleet_fixture_${name}`;
    ctes.set(name, replacement);
    edits.push({ start: declaration.index, end: declaration.index + name.length, replacement });
  }
  for (const reference of masked.matchAll(/\b(?:FROM|JOIN)\b\s*/gi)) {
    const start = reference.index + reference[0].length;
    const rest = masked.slice(start);
    if (rest.startsWith("(")) {
      assert(/^\(\s*(?:SELECT|WITH)\b/i.test(rest), "Unexpected synthetic fixture subquery");
      let depth = 1;
      let end = 1;
      for (; depth > 0 && end < rest.length; end++) {
        if (rest[end] === "(") depth++;
        if (rest[end] === ")") depth--;
      }
      assert(
        depth === 0 && relationEnd.test(rest.slice(end)),
        "Unexpected synthetic fixture subquery suffix"
      );
      continue;
    }
    const relation = /^(\w+(?:\.\w+)?)(\s+FINAL\b)?/i.exec(rest);
    assert(relation, "Unexpected synthetic fixture relation");
    const [, name, final] = relation;
    assert(name);
    const end = start + relation[0].length;
    assert(relationEnd.test(masked.slice(end)), "Unexpected synthetic fixture relation suffix");
    const cte = ctes.get(name);
    const replacement = cte ?? (Object.hasOwn(tables, name) ? tables[name] : undefined);
    assert(replacement && !(final && cte), `No synthetic fixture for ${name}`);
    edits.push({ start, end, replacement });
  }
  for (const { start, end, replacement } of edits.sort((a, b) => b.start - a.start)) {
    sql = sql.slice(0, start) + replacement + sql.slice(end);
  }

  const values = new Map(params);
  return sql.replace(parameter, (_, name, type) => {
    const value = values.get(name);
    assert(value !== undefined, `Missing synthetic fixture parameter: ${name}`);
    assert(
      Object.hasOwn(parameterTypes, type) && parameterTypes[type]?.test(value),
      `Invalid synthetic fixture parameter: ${name}`
    );
    return `CAST(${value}, '${type}')`;
  });
}

function clickHouse(tq: string, statement: string): string {
  const query = statement.trimEnd();
  const separator = query.endsWith(`\n${joinSettings}`) ? ", " : " SETTINGS ";
  const result = Bun.spawnSync(
    [
      tq,
      "sql",
      "--format",
      "JSONEachRow",
      `${query}${separator}max_execution_time=10,max_memory_usage=1500000000`,
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 25_000 }
  );
  const name = /^-- fleet: (\w+)/.exec(statement)?.[1];
  assert(
    result.success,
    `Fleet ${name} synthetic ClickHouse read failed (${result.exitCode}): ${result.stderr.toString()}`
  );
  return result.stdout.toString();
}

const controls = {
  reset: {
    find: "u.batch >= ifNull(x.reset_batch, 0)",
    replace: "1",
    assertion: "Full spend buckets",
  },
  "call-reset": {
    find: "t.batch >= ifNull(x.reset_batch, 0)",
    replace: "1",
    assertion: "Latest call and repeats",
  },
  "call-order": {
    find: "toInt64(9223372036854775807) - 1, c.started_at, 'tool_call'",
    replace: "toInt64(0), c.started_at, 'tool_call'",
    assertion: "First live event",
  },
  "response-order": {
    find: "toInt64(9223372036854775807), u.ts, 'assistant'",
    replace: "toInt64(0), u.ts, 'assistant'",
    assertion: "Tree member first event",
  },
  dedupe: {
    find: "argMax(tuple(ts, cost), b) AS r FROM priced GROUP BY h, s, response",
    replace: "tuple(ts, cost) AS r FROM priced",
    assertion: "Full spend buckets",
  },
  "record-reset-scope": {
    find: `AND ifNull(scope, '') != 'usage'
  GROUP BY host, raw_file`,
    replace: `
  GROUP BY host, raw_file`,
    assertion: "A price-only reset keeps records",
  },
  "member-reset": {
    find: "greatest(l.m.5, ifNull(x.reset_batch, 0)) AS batch",
    replace: "l.m.5 AS batch",
    assertion: "Member batch and record reset",
  },
  "ended-path": {
    find: "WHERE parent_session IN {parents:Array(String)} AND started_at <",
    replace:
      "WHERE parent_session IN {parents:Array(String)} AND coalesce(ended_at, started_at) >= fromUnixTimestamp64Milli({from:Int64}) AND started_at <",
    assertion: "Full pass sessions",
  },
  "price-reset-change": {
    find: `  UNION ALL
  SELECT host, session_id FROM transcripts.resets WHERE (host, batch) IN (SELECT host, batch FROM fresh)`,
    replace: "",
    assertion: "Later detail reads",
  },
  "changed-since": {
    find: "WHERE (host, batch) IN (SELECT host, batch FROM fresh)",
    replace: "WHERE (host, batch) IN (SELECT host, batch FROM fresh) AND 0",
    assertion: "Later detail reads",
  },
  "newest-record": {
    fixture: true,
    find: `,(${newestMessage.join(",")})`,
    replace: "",
    assertion: "Latest live activity",
  },
  "import-start": {
    find: "max(started_at) AS through FROM transcripts.load_starts",
    replace: "max(loaded_at) AS through FROM transcripts.loads FINAL",
    assertion: "Full pass imports",
  },
};

async function runControl(
  name: keyof typeof controls,
  execute: (statement: string) => string,
  baseline: ReadSql
) {
  const control = controls[name];
  const { find, replace, assertion } = control;
  let matched = false;
  try {
    await runFleetSqlWorkload(async (sql, params) => {
      const fixture = "fixture" in control;
      const query = fixture ? fixtureQuery(sql, params) : sql;
      // A control can change a later statement's parameters; that statement then runs live.
      if (!query.includes(find))
        try {
          return await baseline(sql, params);
        } catch {
          return execute(fixtureQuery(sql, params));
        }
      matched = true;
      const altered = query.replace(find, replace);
      return execute(fixture ? altered : fixtureQuery(altered, params));
    });
  } catch (error) {
    if (
      matched &&
      error instanceof assert.AssertionError &&
      error.message.split("\n", 1)[0] === assertion
    )
      return { assertion, error };
    throw error;
  }
  assert(matched, `Control ${name} matched no statement`);
  throw new Error(`Control ${name} did not fail the ${assertion} assertion`);
}

if (import.meta.main) {
  const [control, ...extra] = Bun.argv.slice(2);
  assert(
    extra.length === 0 && (control === undefined || Object.hasOwn(controls, control)),
    `Expected no argument or a control name: ${Object.keys(controls).join(", ")}`
  );
  const tq = Bun.which("tq");
  assert(tq, "Install tq to run the Fleet SQL controls");
  const execute = (statement: string) => clickHouse(tq, statement);
  const live: ReadSql = (sql, params) => execute(fixtureQuery(sql, params));
  if (control !== undefined)
    throw (await runControl(control as keyof typeof controls, execute, live)).error;

  const recording = recordSql(live);
  await runFleetSqlWorkload(recording.read);
  const rows = recording.recordings();
  const baseline = replaySql(rows);
  for (const name of Object.keys(controls) as (keyof typeof controls)[]) {
    const { assertion } = await runControl(name, execute, baseline.read);
    console.log(`${name} control failed as expected: ${assertion}`);
  }
  console.log(`Full and later Fleet reads passed: ${rows.length} exact ClickHouse requests`);
  if (process.env.ACTIVITY_RECORD_FLEET_SQL === "1") {
    await Bun.write(recordingsFile, `${JSON.stringify(rows, null, 2)}\n`);
    console.log(`Wrote ${rows.length} requests to testdata/recorded-sql.json`);
  }
}
