import assert from "node:assert/strict";
import { queries } from "./queries";
import { at, type BoundParameters, h, other, recordSql, runSqlWorkload, s } from "./sql-workload";

const time = (offset: number) => `fromUnixTimestamp64Milli(${at + offset}, 'UTC')`;
const json = (value: unknown) => quote(JSON.stringify(value));
function quote(value: string): string {
  return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
}
const tables: Record<string, string> = {
  "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(3), ended_at Nullable(DateTime64(3)), found_by String, worker_role String, role String, is_deleted UInt8, version UInt64',
    ('DEMO-1','${h}','${s}',${time(100_000)},${time(110_000)},'title','obsolete','',0,0),
    ('DEMO-1','${h}','${s}',${time(8)},${time(1000)},'parent','worker','',0,1),
    ('DEMO-1','${other}','${s}',${time(1000)},${time(2000)},'parent','worker','',0,1),
    ('DEMO-1','${h}','deleted',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-1','${h}','deleted',${time(10)},${time(500)},'title','','worker',1,${(at + 10) * 1000}),
    ('DEMO-1','${h}','left-edge',${time(0)},${time(5)},'title','','worker',0,1),
    ('DEMO-1','${h}','right-edge',${time(120_000)},NULL,'title','','worker',0,1),
    ('DEMO-1','uncovered','farm',${time(10)},NULL,'parent','','worker',0,1),
    ('DEMO-2','${h}','old-comment',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-9','${h}','membership-only',${time(-10)},NULL,'title','','worker',0,1),
    ('A-DEMO-9','${h}','other-project',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-007','fixture-unverified','malformed-link',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-10','${h}','deleted-only',${time(10)},${time(500)},'title','','worker',1,1))`,
  "transcripts.sessions_latest": `values('host String, session_id String, batch Int32, title Nullable(String), cwd Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3))',
    ('${h}','${s}',1,'Legion worker · DEMO-1','/legion/workspaces/example/job/demo-1',${time(6)},${time(990)}),
    ('${other}','${s}',1,NULL,'/legion/workspaces/example/job/demo-2',${time(1002)},${time(1997)}),
    ('uncovered','farm',1,NULL,'/example/agents/farm/demo-1-implementer',${time(11)},NULL))`,
  "events.dispatch_events_public": `values('issue_key String, project String, event_id UInt64, type String, actor_id String, actor_kind String, issued_at DateTime64(3), written_at DateTime64(3), payload String',
    ('DEMO-1','DEMO',1,'issue.created','','user',${time(-30)},${time(-30)},${json({ title: "Child", status: "todo", parent: "DEMO-2", ancestors: ["DEMO-2"] })}),
    ('DEMO-1','DEMO',2,'issue.claimed','${s}','session',${time(20)},${time(25)},'{}'),
    ('DEMO-1','DEMO',3,'issue.updated','','user',${time(30)},${time(130_000)},${json({ title: "Unobserved", status: "done" })}),
    ('DEMO-1','DEMO',4,'comment.created','','user',${time(120_000)},${time(35)},${json({ body: "Outside the window" })}),
    ('DEMO-1','DEMO',5,'artifact.created','','user',${time(55)},${time(50)},${json({ body: "Current label", slug: "fixture" })}),
    ('DEMO-1','DEMO',5,'artifact.created','','user',${time(55)},${time(40)},${json({ body: "Older label", slug: "fixture" })}),
    ('DEMO-2','DEMO',6,'comment.created','','user',${time(-60)},${time(-55)},${json({ title: "Not a snapshot", status: "done", ancestors: ["DEMO-8"] })}),
    ('DEMO-3','DEMO',7,'issue.created','','user',${time(-55)},${time(-50)},${json({ title: "Top level", status: "todo", ancestors: [] })}),
    ('DEMO-4','EXAMPLE',8,'check.finished','','session',${time(-50)},${time(-45)},'{}'),
    ('DEMO-9','DEMO',9,'issue.created','','user',${time(10)},${time(130_000)},${json({ title: "Not observed" })}))`,
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3), _block_number UInt64',
    ('${h}',1,${time(0)},10),('${h}',2,${time(125_000)},20),('${h}',3,${time(140_000)},30),
    ('${h}',4,${time(-1)},0),('${other}',2,${time(-1)},35),('${other}',1,${time(130_000)},40),
    ('uncovered',2,${time(130_000)},45),('fixture-clean',1,${time(119_000)},50),('fixture-held',1,${time(119_000)},60))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${h}',2,'reset',NULL), ('${h}',2,'${s}','usage'), ('${other}',1,'future-reset',NULL))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('${h}',1,'${s}'), ('${h}',1,'old-comment'), ('${h}',2,'old-comment'), ('${h}',3,'old-comment'),
    ('${h}',2,'corrected'), ('${h}',2,'${s}'), ('${h}',3,'${s}'), ('${other}',1,'future'), ('${other}',1,'${s}'),
    ('${h}',4,'membership-only'), ('${h}',4,'left-edge'), ('${h}',4,'other-project'),
    ('${other}',2,'${s}'), ('uncovered',2,'farm'))`,
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3), _block_number UInt64',
    ('${h}','invalidated',${time(115_000)},70), ('${h}','${s}',${time(7)},10),
    ('${h}','other-project',${time(130_001)},80))`,
  "transcripts.load_starts": `values('host String, batch Int32, started_at DateTime64(3)',
    ('${h}',2,${time(124_000)}), ('uncovered',1,${time(2)}), ('fixture-held',2,${time(119_500)}))`,
  "transcripts.messages": `values('host String, session_id String, batch Int32, seq Int64, ts Nullable(DateTime64(3)), role String, kind String, text String, raw_file String, raw_line Int64, source_entry_id Nullable(String), source_entry_row Nullable(Int64)',
    ('${h}','${s}',1,1,${time(4)},'assistant','assistant','too early','sample.jsonl',1,NULL,NULL),
    ('${h}','${s}',1,2,${time(8)},'assistant','assistant','first','sample.jsonl',2,'fixture-entry',0),
    ('${h}','${s}',1,2,${time(8)},'user','user','second','sample.jsonl',2,'fixture-entry',1),
    ('${h}','${s}',1,2,${time(8)},'user','user','second','sample.jsonl',2,'fixture-entry',1),
    ('${h}','${s}',2,2,${time(8)},'user','user','second','sample.jsonl',2,'fixture-entry',1),
    ('${other}','${s}',1,4,${time(8)},'assistant','assistant','wrong host','sample.jsonl',4,NULL,NULL),
    ('${h}','${s}',1,5,${time(120_000)},'assistant','assistant','right edge','sample.jsonl',5,NULL,NULL),
    ('${h}','${s}',1,6,${time(60_010)},'compaction','system','included marker','sample.jsonl',6,NULL,NULL),
    ('${other}','${s}',1,7,${time(60_010)},'compaction','system','not yet imported','sample.jsonl',7,NULL,NULL),
    ('${h}','${s}',1,8,${time(60_002)},'assistant','assistant','before display bucket boundary','sample.jsonl',8,NULL,NULL),
    ('${h}','${s}',2,9,${time(30)},'assistant','assistant','newly observed append','sample.jsonl',9,NULL,NULL),
    ('${h}','${s}',3,10,${time(35)},'assistant','assistant','unobserved append','sample.jsonl',10,NULL,NULL))`,
  "transcripts.calls": `values('host String, session_id String, batch Int32, call_id String, started_at Nullable(DateTime64(3)), tool Nullable(String), intent Nullable(String), command Nullable(String), rev Int64',
    ('${h}','${s}',3,'call',${time(120_000)},'tool',NULL,'outside',1),
    ('${h}','late-tool',3,'late-call',${time(25)},'tool',NULL,'unobserved replacement',2))`,
  "events.session_intervals_epochs": "values('epoch UInt64', (6), (7))",
  "events.session_state_sets": `values('host String, session_id String, classifier String, outcome String, version UInt64, cut_loads Int64, cut_inval Int64, epoch UInt64, intervals Array(Tuple(state String, started_at DateTime64(3), ended_at DateTime64(3), clock String, counted UInt8))',
    ('${h}','${s}','r-old','ok',1,10,0,6,[('model',${time(8)},${time(900)},'whole',1)]),
    ('${h}','${s}','r-current','ok',2,30,10,7,[('stalled',${time(8)},${time(900)},'whole',1),('tool_work',${time(900)},${time(1000)},'120',1)]),
    ('${h}','old-comment','r-current','ok',3,20,0,7,[('model',${time(10)},${time(500)},'whole',1)]),
    ('${other}','${s}','r-current','ok',2,40,0,6,[('model',${time(1000)},${time(2000)},'whole',1)]),
    ('uncovered','farm','r-current','ok',1,45,0,7,[]),
    ('${h}','membership-only','r-current','ok',1,0,0,7,[]),
    ('${h}','other-project','r-current','ok',1,0,0,7,[]),
    ('${h}','left-edge','r-current','ok',1,0,0,7,[]),
    ('${h}','left-edge','r-current','refused',2,0,0,7,[]))`,
  "events.session_intervals_lag": `values('host String, cut_taken_at Nullable(DateTime64(3)), held_since Nullable(DateTime64(3)), pending_sessions UInt64, refused_sessions UInt64, commits_above_cut UInt64, invalidations_above_cut UInt64',
    ('${h}',${time(125_000)},NULL,1,0,0,0),
    ('fixture-clean',${time(119_500)},NULL,0,0,0,0),
    ('fixture-held',${time(119_500)},${time(119_500)},2,0,1,0))`,
  "events.stage_visits_public": `values('issue_key String, vid String, stage String, started_at Nullable(DateTime64(3)), result String',
    ('DEMO-1','visit-id','review',${time(123)},'done'))`,
  "events.issue_pull_requests_public": `values('issue_key String, repo String, number UInt64, opened_at Nullable(DateTime64(3)), merged_at Nullable(DateTime64(3)), closed_at Nullable(DateTime64(3))',
    ('DEMO-1','example/example',1,${time(100)},${time(200)},NULL))`,
};

// Restrict the SQL passed to the read-only store to local expressions over inline rows.
const localFunctions = new Set(
  `and any argmax argmaxif arraydistinct arrayexists arrayfilter arrayjoin arraypushback arrayzip
   as assumenotnull cast coalesce concat count countif distinct empty extract from
   fromunixtimestamp64milli groupuniqarray has hex if ifnull in isnull join jsonextract jsonextractstring
   match max maxornull min multiif not nullif on or over qualify select sha256 startswith substringutf8
   sum toint64 tojsonstring tostartofminute tostring touint8 touint64 tounixtimestamp64milli tuple upper
   where with`.split(/\s+/)
);

export function fixtureQuery(sql: string, params: BoundParameters): string {
  const masked = sql.replace(/'(?:\\.|''|[^'\\])*'|`(?:from|to)`|\{\w+:[^}]+\}/g, (value) =>
    (value[0] === "{" ? "?" : "").padEnd(value.length)
  );
  assert(
    !/[;'"#`]|--|\/\*|\b(?:SETTINGS|FORMAT|INTO)\b/i.test(masked),
    "Unsupported SQL in synthetic fixture"
  );
  assert(!/\bIN\b\s*[^\s(?]/i.test(masked), "Unexpected synthetic fixture IN operand");
  for (const [, name] of masked.matchAll(/\b(\w+)\s*\(/g)) {
    assert(
      name !== undefined && localFunctions.has(name.toLowerCase()),
      `Unexpected synthetic fixture function: ${name}`
    );
  }
  const ctes = new Map<string, string>();
  const edits: { start: number; end: number; replacement: string }[] = [];
  for (const declaration of masked.matchAll(/\b(\w+)\s+AS\s*\(\s*(?:SELECT|WITH)\b/gi)) {
    const name = declaration[1];
    assert(name);
    const replacement = `activity_inline_fixture_${name}`;
    ctes.set(name, replacement);
    edits.push({ start: declaration.index, end: declaration.index + name.length, replacement });
  }
  const relationEnd =
    /^(?:\s+AS\s+\w+)?\s*(?:$|\)|(?:WHERE|JOIN|LEFT|RIGHT|FULL|INNER|CROSS|ON|USING|PREWHERE|ORDER|GROUP|ARRAY|QUALIFY|LIMIT|UNION)\b)/i;
  for (const reference of masked.matchAll(/\b(ARRAY\s+JOIN|FROM|JOIN)\b\s*/gi)) {
    if (reference[0].trim().toUpperCase().startsWith("ARRAY")) continue;
    const start = reference.index + reference[0].length;
    const source = /^(\w+(?:\.\w+)?)(\s+FINAL\b)?/i.exec(masked.slice(start));
    if (masked[start] === "(") {
      assert(
        /^\(\s*(?:SELECT|WITH)\b/i.test(masked.slice(start)),
        "Unexpected synthetic fixture subquery"
      );
      let depth = 1;
      let end = start + 1;
      for (; depth > 0 && end < masked.length; end++) {
        if (masked[end] === "(") depth++;
        if (masked[end] === ")") depth--;
      }
      assert(depth === 0, "Unclosed synthetic fixture subquery");
      assert(relationEnd.test(masked.slice(end)), "Unexpected synthetic fixture subquery suffix");
      continue;
    }
    assert(source, "Unexpected synthetic fixture relation");
    const [, name, final] = source;
    assert(name !== undefined, "Missing synthetic fixture relation");
    const end = start + source[0].length;
    assert(relationEnd.test(masked.slice(end)), "Unexpected synthetic fixture relation suffix");
    const cte = ctes.get(name);
    if (cte !== undefined && !final) {
      edits.push({ start, end, replacement: cte });
      continue;
    }
    const rows = Object.hasOwn(tables, name) ? tables[name] : undefined;
    assert(rows, `No synthetic fixture relation for ${name}`);
    // Resolve the entire row before the emitted query applies its tombstone and window filters.
    const latest =
      name === "events.issue_sessions" && final
        ? " ORDER BY version DESC LIMIT 1 BY issue_key, host, session_id"
        : "";
    edits.push({ start, end, replacement: `(SELECT * FROM ${rows}${latest})` });
  }
  for (const { start, end, replacement } of edits.sort((a, b) => b.start - a.start)) {
    sql = sql.slice(0, start) + replacement + sql.slice(end);
  }
  const values = new Map(params);
  return sql.replace(/\{(\w+):([^}]+)\}/g, (_, key, type) => {
    const value = values.get(key);
    assert(value !== undefined, `Missing synthetic fixture parameter ${key}`);
    if (type === "String") {
      assert(/^[a-zA-Z0-9_-]*$/.test(value), "Unexpected synthetic fixture string");
      return `CAST(${quote(value)}, 'String')`;
    }
    if (type === "Array(String)") {
      assert(
        /^\[(?:'[a-zA-Z0-9_-]+'(?:,'[a-zA-Z0-9_-]+')*)?\]$/.test(value),
        "Unexpected synthetic fixture array"
      );
    } else {
      assert(
        /^(?:U?Int(?:8|32|64))$/.test(type) && /^-?\d+$/.test(value),
        "Unexpected synthetic fixture integer"
      );
    }
    return `CAST(${value}, '${type}')`;
  });
}

function readClickHouse(tq: string, sql: string) {
  const output = Bun.spawnSync(
    [
      tq,
      "sql",
      "--format",
      "JSONEachRow",
      `${sql} SETTINGS max_execution_time=10,max_memory_usage=1500000000`,
    ],
    { stdout: "pipe", stderr: "pipe", timeout: 25_000 }
  );
  assert(
    output.success,
    `Synthetic ClickHouse read failed (${output.exitCode}): ${output.stderr.toString()}`
  );
  return output.stdout.toString();
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(tq, "Install tq to run the synthetic SQL controls");
  const names = new Set<string>(Object.values(queries));
  const recording = recordSql((sql, params) => {
    assert(names.has(sql), "The synthetic recorder accepts only emitted Activity source SQL");
    return readClickHouse(tq, fixtureQuery(sql, params));
  });
  const versionRows = readClickHouse(
    tq,
    fixtureQuery(
      `SELECT session_id, worker_role, is_deleted FROM events.issue_sessions
       WHERE (issue_key = 'DEMO-1' AND host = '${h}' AND session_id IN ('${s}', 'deleted'))
          OR (issue_key = 'DEMO-007' AND host = 'fixture-unverified')
       ORDER BY session_id, version`,
      []
    )
  )
    .trim()
    .split("\n")
    .map((row) => JSON.parse(row));
  assert.deepEqual(versionRows, [
    { session_id: "deleted", worker_role: "", is_deleted: 0 },
    { session_id: "deleted", worker_role: "", is_deleted: 1 },
    { session_id: "malformed-link", worker_role: "", is_deleted: 0 },
    { session_id: "same-id", worker_role: "obsolete", is_deleted: 0 },
    { session_id: "same-id", worker_role: "worker", is_deleted: 0 },
  ]);
  console.log(
    "raw membership control: contradictory live revisions, a tombstone and a malformed issue key"
  );
  await runSqlWorkload(recording.read);
  const rows = recording.recordings();
  console.log(
    `${rows.length} exact source requests: ClickHouse → reader → writer → ranked Timeline and Overview`
  );
  if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL === "1") {
    await Bun.write(
      new URL("./testdata/recorded-sql.json", import.meta.url),
      `${JSON.stringify(rows, null, 2)}\n`
    );
  }
}
