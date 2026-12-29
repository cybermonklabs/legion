import assert from "node:assert/strict";
import { unmatchedSkillOffers } from "../../shared/skills";
import { parseSkillLoads } from "../skill-loads";
import {
  readSessionSkills,
  readSkillParent,
  readSkillSubagents,
  skillCallsQuery,
  skillHistoryCallsQuery,
  skillPriorCallsQuery,
  workflowSkillSessionsQuery,
} from "../surfaces/timeline/skills";
import {
  experimentMembershipQuery,
  labelMembershipQuery,
  readLabelMemberships,
} from "./experiments";
import { createSources } from "./index";
import { queries } from "./queries";
import {
  at,
  type BoundParameters,
  experimentHost,
  experimentId,
  experimentRole,
  experimentSession,
  h,
  hostlessSession,
  legacyHost,
  legacyId,
  legacyRoot,
  legacySession,
  other,
  recordSql,
  runSqlWorkload,
  s,
  sqlCut,
} from "./sql-workload";
import { createReader, type StoreReader } from "./store";
import { storeAnswer } from "./store.fixture";

const time = (offset: number) => `fromUnixTimestamp64Milli(${at + offset}, 'UTC')`;
const json = (value: unknown) => quote(JSON.stringify(value));
function quote(value: string): string {
  return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
}
const modernRoot = "/linux-experiments/linux-experiments";
const tables: Record<string, string> = {
  "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(3), ended_at Nullable(DateTime64(3)), found_by String, worker_role String, role String, is_deleted UInt8, version UInt64',
    ('DEMO-1','${h}','${s}',${time(100_000)},${time(110_000)},'title','obsolete','',0,0),
    ('DEMO-1','${h}','${s}',${time(8)},${time(1000)},'parent','worker','',0,1),
    ('DEMO-1','${other}','${s}',${time(1000)},${time(2000)},'parent','worker','',0,1),
    ('DEMO-1','${h}','deleted',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-1','${h}','deleted',${time(10)},${time(500)},'title','','worker',1,${(at + 10) * 1000}),
    ('DEMO-1','${h}','left-edge',${time(0)},${time(5)},'title','','worker',0,1),
    ('DEMO-1','${h}','right-edge',${time(120_000)},NULL,'title','','worker',0,1),
    ('DEMO-1','uncovered','farm',${time(10)},NULL,'cwd','','worker',0,1),
    ('DEMO-1','','${hostlessSession}',${time(10)},${time(500)},'claim','','worker',0,1),
    ('DEMO-2','${h}','old-comment',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-9','${h}','membership-only',${time(-10)},NULL,'title','','worker',0,1),
    ('A-DEMO-9','${h}','other-project',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-007','fixture-unverified','malformed-link',${time(10)},${time(500)},'title','','worker',0,1),
    ('DEMO-10','${h}','deleted-only',${time(10)},${time(500)},'title','','worker',1,1),
    ('DEMO-6','${h}','stale-link',${time(-100)},${time(-50)},'title','','worker',0,1),
    ('DEMO-6','fixture-late','late-batch',${time(-100)},${time(-50)},'title','','worker',0,1))`,
  "transcripts.sessions": `values('host String, session_id String, batch Int32, title Nullable(String), cwd Nullable(String), path Nullable(String), role Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3))',
    ('${h}','${s}',1,'Legion worker · DEMO-1','/legion/workspaces/example/job/demo-1',NULL,NULL,${time(6)},${time(990)}),
    ('${h}','stale-link',1,'Legion worker · DEMO-6',NULL,NULL,NULL,${time(-100)},${time(3000)}),
    ('fixture-late','late-batch',1,'Legion worker · DEMO-6',NULL,NULL,NULL,${time(-100)},${time(3000)}),
    ('${other}','${s}',1,NULL,'/legion/workspaces/example/job/demo-2',NULL,NULL,${time(1002)},${time(1997)}),
    ('uncovered','farm',1,NULL,'/example/agents/farm/demo-1-implementer',NULL,NULL,${time(11)},NULL),
    ('${experimentHost}','${experimentSession}',1,'',NULL,'${modernRoot}/${experimentId}/omp/run.jsonl','${experimentRole}',${time(59_000)},${time(61_000)}),
    ('${experimentHost}','${experimentSession}',3,'Replacement title',NULL,'${modernRoot}/fixture-renamed/omp/run.jsonl','new-role',${time(59_100)},NULL),
    ('${experimentHost}','${experimentSession}',4,NULL,NULL,'${modernRoot}/fixture-pending/omp/run.jsonl',NULL,${time(59_200)},NULL),
    ('${experimentHost}','fixture-loose-path',1,'${experimentId}',NULL,'/fixture/linux-experiments/trials/Example',NULL,${time(100)},${time(200)}),
    ('${experimentHost}','fixture-uppercase-id',1,NULL,NULL,'${modernRoot}/Fixture-Upper/codex/run.jsonl',NULL,${time(100)},${time(200)}),
    ('${experimentHost}','fixture-notes-path',1,NULL,'${modernRoot}/${experimentId}/omp/run.jsonl','${modernRoot}/fixture-notes/notes/run.jsonl',NULL,${time(100)},${time(200)}),
    ('${legacyHost}','${experimentSession}',1,NULL,NULL,'${modernRoot}/${experimentId}/omp/run.jsonl',NULL,${time(100)},${time(200)}),
    ('${experimentHost}','${legacySession}',1,NULL,'${legacyRoot}/${legacyId}',NULL,NULL,${time(100)},${time(200)}),
    ('${legacyHost}','${legacySession}',1,'Not the trial name','${legacyRoot}/${legacyId}',NULL,'${experimentRole}',${time(100)},${time(200)}),
    ('${legacyHost}','fixture-legacy-container',1,NULL,'${legacyRoot}/trials',NULL,NULL,${time(100)},${time(200)}),
    ('${legacyHost}','fixture-legacy-nested',1,NULL,'${legacyRoot}/${legacyId}/subdir',NULL,NULL,${time(100)},${time(200)}),
    ('${legacyHost}','fixture-legacy-sibling',1,NULL,'${legacyRoot}-other/${legacyId}',NULL,NULL,${time(100)},${time(200)}),
    ('${experimentHost}','fixture-ended-at-from',1,'Unrelated title',NULL,'${modernRoot}/fixture-edge/claude/run.jsonl','${experimentRole}',${time(0)},${time(5)}),
    ('${experimentHost}','fixture-ended-at-from',3,'No experiment',NULL,'${modernRoot}/fixture-edge/notes/run.jsonl','${experimentRole}',${time(0)},${time(5)}),
    ('${experimentHost}','fixture-started-at-from',1,NULL,NULL,'${modernRoot}/fixture-edge/codex/run.jsonl','${experimentRole}',${time(5)},NULL),
    ('${experimentHost}','fixture-ended-before-from',1,NULL,NULL,'${modernRoot}/fixture-edge/omp/run.jsonl',NULL,${time(0)},${time(4)}),
    ('${experimentHost}','fixture-started-before-from',1,NULL,NULL,'${modernRoot}/fixture-edge/omp/run.jsonl',NULL,${time(4)},NULL),
    ('${experimentHost}','fixture-started-at-to',1,NULL,NULL,'${modernRoot}/fixture-edge/omp/run.jsonl',NULL,${time(120_000)},NULL),
    ('${experimentHost}','fixture-late-run',2,NULL,NULL,'${modernRoot}/fixture-late/omp/run.jsonl',NULL,${time(100)},${time(200)}),
    ('${experimentHost}','fixture-at-observation',3,NULL,NULL,'${modernRoot}/fixture-load-edge/omp/run.jsonl',NULL,${time(100)},${time(200)}),
    ('${experimentHost}','fixture-uncommitted-run',4,NULL,NULL,'${modernRoot}/fixture-uncommitted/omp/run.jsonl',NULL,${time(100)},${time(200)}))`,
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
    ('${h}',4,${time(-1)},0),('fixture-late',1,${time(500_000)},95),('${other}',2,${time(-1)},35),('${other}',1,${time(130_000)},40),
    ('uncovered',2,${time(130_000)},45),('fixture-clean',1,${time(119_000)},50),('fixture-held',1,${time(119_000)},60),
    ('${experimentHost}',1,${time(60_100)},80),('${experimentHost}',2,${time(125_000)},81),
    ('${experimentHost}',3,${time(130_000)},82),('${legacyHost}',1,${time(60_100)},83),('',1,${time(200)},90))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${h}',2,'reset',NULL), ('${h}',2,'${s}','usage'), ('${other}',1,'future-reset',NULL))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('${h}',1,'${s}'), ('${h}',1,'old-comment'), ('${h}',2,'old-comment'), ('${h}',3,'old-comment'),
    ('${h}',2,'corrected'), ('${h}',2,'${s}'), ('${h}',3,'${s}'), ('${other}',1,'future'), ('${other}',1,'${s}'),
    ('${h}',4,'membership-only'), ('${h}',4,'left-edge'), ('${h}',4,'other-project'),
    ('${h}',1,'future-invalidation'), ('${h}',1,'compacted-work'), ('${h}',99,'compacted-work'),
    ('${other}',2,'${s}'), ('uncovered',2,'farm'),
    ('${experimentHost}',1,'${experimentSession}'), ('${experimentHost}',2,'${experimentSession}'), ('${experimentHost}',3,'${experimentSession}'),
    ('${experimentHost}',4,'${experimentSession}'),
    ('${experimentHost}',2,'fixture-late-run'), ('${legacyHost}',1,'${legacySession}'))`,
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3), _block_number UInt64',
    ('${h}','invalidated',${time(115_000)},70), ('${h}','${s}',${time(7)},10),
    ('${h}','other-project',${time(130_001)},80), ('${h}','future-invalidation',${time(130_001)},80))`,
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
    ('${h}','${s}',3,10,${time(35)},'assistant','assistant','unobserved append','sample.jsonl',10,NULL,NULL),
    ('${experimentHost}','${experimentSession}',1,1,${time(59_020)},'assistant','assistant','Synthetic experiment activity','run.jsonl',1,NULL,NULL),
    ('${legacyHost}','${legacySession}',1,1,${time(150)},'assistant','assistant','Synthetic legacy activity','run.jsonl',1,NULL,NULL),
    ('${legacyHost}','${experimentSession}',1,1,${time(150)},'assistant','assistant','Wrong corpus','run.jsonl',1,NULL,NULL),
    ('${experimentHost}','${legacySession}',1,1,${time(150)},'assistant','assistant','Wrong corpus','run.jsonl',1,NULL,NULL),
    ('','${hostlessSession}',1,1,${time(20)},'assistant','assistant','Hostless activity must not publish','sample.jsonl',1,NULL,NULL))`,
  "transcripts.calls": `values('host String, session_id String, batch Int32, call_id String, started_at Nullable(DateTime64(3)), tool Nullable(String), intent Nullable(String), command Nullable(String), rev Int64',
    ('${h}','${s}',3,'call',${time(120_000)},'tool',NULL,'outside',1),
    ('${h}','late-tool',3,'late-call',${time(25)},'tool',NULL,'unobserved replacement',2),
    ('${experimentHost}','${experimentSession}',1,'run-call',${time(60_030)},'tool',NULL,'synthetic check',1))`,
  "events.session_intervals_epochs": "values('epoch UInt64', (6), (7))",
  "events.session_state_sets": `values('host String, session_id String, classifier String, outcome String, version UInt64, cut_loads Int64, cut_inval Int64, epoch UInt64, intervals Array(Tuple(state String, started_at DateTime64(3), ended_at DateTime64(3), clock String, counted UInt8))',
    ('${h}','${s}','r-old','ok',1,10,0,6,[('model',${time(8)},${time(900)},'whole',1)]),
    ('${h}','${s}','r6-2026-12-22.2','ok',2,30,10,7,[('stalled',${time(8)},${time(900)},'whole',1),('tool_work',${time(900)},${time(1000)},'120',1)]),
    ('${h}','old-comment','r-current','ok',3,20,0,7,[('model',${time(10)},${time(500)},'whole',1)]),
    ('${other}','${s}','r-current','ok',2,40,0,6,[('model',${time(1000)},${time(2000)},'whole',1)]),
    ('uncovered','farm','r-current','ok',1,45,0,7,[]),
    ('${h}','membership-only','r-current','ok',1,0,0,7,[]),
    ('${h}','other-project','r-current','ok',1,0,0,7,[]),
    ('${h}','future-invalidation','r-current','ok',1,10,80,7,[]),
    ('${h}','compacted-work','r-current','ok',1,90,0,7,[]),
    ('${h}','left-edge','r-current','ok',1,0,0,7,[]),
    ('${h}','left-edge','r-current','refused',2,0,0,7,[]),
    ('${experimentHost}','${experimentSession}','r6-2026-12-22.2','ok',4,81,0,7,[('model',${time(59_000)},${time(61_000)},'whole',1)]))`,
  "events.session_intervals_cuts": `values('taken_at DateTime64(3), cut_loads Int64, cut_inval Int64',
    (${time(100_000)},40,70), (${time(125_000)},60,80))`,
  "events.stage_visits_public": `values('project String, issue_key String, vid String, stage String, started_at Nullable(DateTime64(3)), result String',
    ('DEMO','DEMO-1','visit-id','review',${time(123)},'done'))`,
  "events.issue_pull_requests_public": `values('issue_key String, repo String, number UInt64, opened_at Nullable(DateTime64(3)), merged_at Nullable(DateTime64(3)), closed_at Nullable(DateTime64(3))',
    ('DEMO-1','example/example',1,${time(100)},${time(200)},NULL))`,
  // The store has no `claim_periods` column until the store adds it.
  "system.columns": `values('database String, table String, name String',
    ('events','issue_sessions','found_by'), ('events','issue_sessions','version'))`,
};

// Restrict the SQL passed to the read-only store to local expressions over inline rows.
const localFunctions = new Set(
  `and any argmax argmaxif argmaxornull arraydistinct arrayexists arrayfilter arrayfirst arrayjoin arraymap arraymax arraymin arraypushback arrayzip
   as assumenotnull cast char coalesce concat count countif distinct empty extract extractall from greatest
   fromunixtimestamp64milli grouparray groupuniqarray has hex if ifnull in isnull join jsonextract jsonextractstring
   least length match max maxornull maxornullif min minornull multiif not nullif on or over position qualify row_number select sha256 startswith substring substringutf8
   sum todatetime64 toint64 tojsonstring tonullable tostartofminute tostring touint8 touint64 touint64ornull tounixtimestamp64milli toyyyymm tuple
   tupleelement upper using nullable prewhere where with`.split(/\s+/)
);

export function fixtureQuery(
  sql: string,
  params: BoundParameters,
  replaced: Record<string, string> = {}
): string {
  const resetFixture =
    (sql === queries.recoverableWork || sql === queries.recoverableWorkProofs) &&
    params.some(([name, value]) => name === "hosts" && value === recoveryHostsParam);
  const skillFixture =
    sql === skillCallsQuery || sql === skillPriorCallsQuery || sql === skillHistoryCallsQuery;
  const relations: Record<string, string> = {
    ...tables,
    ...(resetFixture ? recoveryResetRelations : {}),
    ...replaced,
  };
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
    assert(
      relationEnd.test(masked.slice(end)),
      `Unexpected synthetic fixture suffix after ${name}: ${masked.slice(end, end + 60)}`
    );
    const cte = ctes.get(name);
    if (cte !== undefined && !final) {
      edits.push({ start, end, replacement: cte });
      continue;
    }
    const sessionView = name === "transcripts.sessions_latest";
    const rows = sessionView
      ? relations["transcripts.sessions"]
      : Object.hasOwn(relations, name)
        ? relations[name]
        : undefined;
    assert(rows, `No synthetic fixture relation for ${name}`);
    const latest = sessionView
      ? " ORDER BY batch DESC LIMIT 1 BY host, session_id"
      : name === "events.issue_sessions" && final
        ? " ORDER BY version DESC LIMIT 1 BY issue_key, host, session_id"
        : "";
    edits.push({ start, end, replacement: `(SELECT * FROM ${rows}${latest})` });
  }
  for (const { start, end, replacement } of edits.sort((a, b) => b.start - a.start)) {
    sql = sql.slice(0, start) + replacement + sql.slice(end);
  }
  // The inline relations have no MergeTree marks. Keep the same predicate as a logical filter.
  if (sql.includes(" PREWHERE ")) {
    assert.equal((sql.match(/\bPREWHERE\b/g) ?? []).length, 1);
    sql = sql.replace(" PREWHERE (host, session_id) IN ", " WHERE (host, session_id) IN ");
    if (skillFixture) {
      sql = sql
        .replace("PREWHERE host = ", "WHERE host = ")
        .replace("WHERE tool = 'Skill'", "AND (tool = 'Skill'")
        .replace(
          "OR position(command, concat(char(92), 'u')) > 0",
          "OR position(command, concat(char(92), 'u')) > 0)"
        );
    }
    sql = sql.replace(/( AND outcome = 'ok')\s+WHERE /, "$1 AND ");
    assert(!/\bPREWHERE\b/.test(sql), "Unexpected synthetic prefilter");
  }
  const values = new Map(params);
  return sql.replace(/\{(\w+):([^}]+)\}/g, (_, key, type) => {
    const value = values.get(key);
    assert(value !== undefined, `Missing synthetic fixture parameter ${key}`);
    if (key === "legacyHost" || key === "legacyRoot") {
      const expected = key === "legacyHost" ? legacyHost : legacyRoot;
      assert(type === "String" && value === expected, `Unexpected synthetic fixture ${key}`);
      return `CAST(${quote(expected)}, 'String')`;
    }
    if (type === "String") {
      assert(/^[a-zA-Z0-9_-]*$/.test(value), "Unexpected synthetic fixture string");
      return `CAST(${quote(value)}, 'String')`;
    }
    if (type === "Array(String)") {
      const array =
        key === "revisions"
          ? /^\[(?:'\d*'(?:,'\d*')*)?\]$/
          : /^\[(?:'[a-zA-Z0-9_-]+'(?:,'[a-zA-Z0-9_-]+')*)?\]$/;
      assert(array.test(value), "Unexpected synthetic fixture array");
    } else {
      assert(
        /^(?:U?Int(?:8|32|64))$/.test(type) && /^-?\d+$/.test(value),
        "Unexpected synthetic fixture integer"
      );
    }
    return `CAST(${value}, '${type}')`;
  });
}

const recoveryHost = "fixture-recovery";
const recoverySessions = ["append", "covered", "future", "held", "reset", "usage"];
const recoveryHostsParam = `[${recoverySessions.map(() => quote(recoveryHost)).join(",")}]`;
const recoveryResetRelations = {
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3), _block_number UInt64',
    ('${recoveryHost}',1,${time(1000)},10), ('${recoveryHost}',2,${time(5000)},20),
    ('${recoveryHost}',4,${time(20_000)},15), ('fixture-neighbor',3,${time(500)},5))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${recoveryHost}',2,'reset',NULL), ('${recoveryHost}',2,'covered','session'),
    ('${recoveryHost}',3,'held',NULL), ('${recoveryHost}',4,'future',NULL),
    ('${recoveryHost}',3,'usage','usage'), ('fixture-neighbor',3,'append',NULL))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ${recoverySessions.map((id) => `('${recoveryHost}',1,'${id}')`).join(",")},
    ('${recoveryHost}',2,'append'), ('${recoveryHost}',2,'covered'))`,
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3), _block_number UInt64',
    ('fixture-neighbor','append',${time(7000)},30))`,
  "events.session_intervals_cuts": `values('taken_at DateTime64(3), cut_loads Int64, cut_inval Int64',
    (${time(10_000)},20,30))`,
  "events.session_state_sets": `values('host String, session_id String, classifier String, outcome String, version UInt64, cut_loads Int64, cut_inval Int64, epoch UInt64, intervals Array(Tuple(state String, started_at DateTime64(3), ended_at DateTime64(3), clock String, counted UInt8))',
    ${recoverySessions
      .map(
        (id) => `('${recoveryHost}','${id}','fixture','ok',1,${id === "future" ? 20 : 10},0,7,
        [('model',${time(10)},${time(110)},'whole',1)])`
      )
      .join(",")},
    ('${recoveryHost}','covered','fixture','ok',2,20,0,7,[('model',${time(200)},${time(430)},'whole',1)]))`,
};

export async function verifyRecoveryResets(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const params = Object.entries({
    from: String(at),
    to: String(at + 10_000),
    observedAt: String(at + 20_000),
    issueKeys: "[]",
    hosts: recoveryHostsParam,
    sessions: `[${recoverySessions.map(quote).join(",")}]`,
    revisions: "['1','2','1','1','1','1']",
  });
  const ndjson = await read(queries.recoverableWork, params);
  const rows = ndjson
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line))
    .sort((a, b) => a.sessionId.localeCompare(b.sessionId))
    .map(({ sessionId, revision, from, to, completeThrough }) => [
      sessionId,
      revision,
      Number(to) - Number(from),
      Number(completeThrough),
    ]);
  assert.deepEqual(rows, [
    ["append", "1", 100, 1_900_000_021_000],
    ["covered", "2", 230, 1_900_000_025_000],
    ["usage", "1", 100, 1_900_000_021_000],
  ]);
  const proofNdjson = await read(queries.recoverableWorkProofs, params);
  const proofs = proofNdjson
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line))
    .sort((a, b) => a.sessionId.localeCompare(b.sessionId));
  assert.deepEqual(proofs, [
    {
      host: "fixture-recovery",
      sessionId: "append",
      revision: "1",
      completeThrough: 1_900_000_021_000,
    },
    {
      host: "fixture-recovery",
      sessionId: "covered",
      revision: "2",
      completeThrough: 1_900_000_025_000,
    },
    {
      host: "fixture-recovery",
      sessionId: "usage",
      revision: "1",
      completeThrough: 1_900_000_021_000,
    },
  ]);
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

/** Exercise the transcript snapshot and child page SQL against inline fixture rows. */
export async function verifySkillTranscriptCoverage(
  read: (sql: string) => string | Promise<string>
) {
  const committedAt = time(sqlCut.observedAt - at - 1);
  const cutoff = time(sqlCut.observedAt - at);
  const publishedVersion = sqlCut.observedAt * 1000;
  const from = sqlCut.from - at;
  const to = sqlCut.to - at;
  const offer = (name: string) => json(`<skills>\n- ${name}: Example guide.\n</skills>`);
  const heldHost = "fixture-held";
  const relations = {
    "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3)',
      ('${h}',1,${committedAt}), ('${h}',2,${cutoff}), ('${h}',4,${committedAt}),
      ('${other}',1,${committedAt}), ('${heldHost}',1,${committedAt}), ('${heldHost}',2,${cutoff}))`,
    "transcripts.calls": `values('host String, session_id String, batch Int32, started_at Nullable(DateTime64(3))',
      ('${heldHost}','held',1,${time(10)}), ('${h}','append-only',2,${time(10)}),
      ('${h}','earlier-call',1,${time(-1)}), ('${h}','replaced-file',1,${time(10)}))`,
    "transcripts.tool_calls": `values(${quote("host String, session_id String, call_id String, raw_file String, tool Nullable(String), command Nullable(String), started_at Nullable(DateTime64(3, 'UTC')), ended_at Nullable(DateTime64(3, 'UTC')), is_error Nullable(Bool), exit_code Nullable(Int64), is_async Nullable(Bool), result_line Nullable(Int64), batch Int32, rev Int32")},
      ('${heldHost}','held','read','fixture.jsonl','read','{"path":"skill://fixture"}',${time(10)},${time(11)},false,NULL,false,2,1,1),
      ('${h}','append-only','append','fixture.jsonl','ordinary','',${time(10)},NULL,NULL,NULL,NULL,NULL,2,1),
      ('${h}','earlier-call','earlier','fixture.jsonl','ordinary','',${time(-1)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','undated-call','call','fixture.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','undated-pending','call','fixture.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','undated-pending','call','fixture.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,2,2),
      ('${h}','undated-invalidated','call','fixture.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','committed-at-end','call','fixture.jsonl','ordinary','',${time(to)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${other}','silent','call','other.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','replaced-file','undated','fixture.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','dated-over-undated','revised','fixture.jsonl','ordinary','',NULL,NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','dated-over-undated','revised','fixture.jsonl','ordinary','',${time(10)},NULL,NULL,NULL,NULL,NULL,1,2),
      ('${h}','undated-offer','revised','fixture.jsonl','read',${json({ path: "skill://earlier-version" })},${time(10)},${time(11)},false,NULL,false,1,1,1),
      ('${h}','undated-offer','revised','fixture.jsonl','read',${json({ path: "skill://offered-guide" })},NULL,${time(12)},false,NULL,false,2,1,2),
      ('${h}','undated-offer','comparison','fixture.jsonl','read',${json({ path: "skill://comparison-guide" })},${time(13)},${time(14)},false,NULL,false,3,1,1),
      ('${h}','dated-offer','comparison','fixture.jsonl','read',${json({ path: "skill://comparison-guide" })},${time(13)},${time(14)},false,NULL,false,3,1,1),
      ('${h}','offer-edges','before','fixture.jsonl','ordinary','',${time(from - 1)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','offer-edges','from','fixture.jsonl','ordinary','',${time(from)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','offer-edges','inside','fixture.jsonl','ordinary','',${time(to - 1)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','offer-edges','to','fixture.jsonl','ordinary','',${time(to)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','replaced-file','old','fixture.jsonl','ordinary','',${time(10)},NULL,NULL,NULL,NULL,NULL,1,1))`,
    "transcripts.messages": `values('host String, session_id String, batch Int32, ts Nullable(DateTime64(3)), kind String, text String, raw_file String, raw_line Int64, tool_call_id Nullable(String)',
      ('${heldHost}','held',1,${time(11)},'tool_result','[Skill file: /fixture/SKILL.md]','fixture.jsonl',2,'read'),
      ('${h}','undated-offer',1,${time(11)},'tool_result','[Skill file: /earlier-version/SKILL.md]','fixture.jsonl',1,'revised'),
      ('${h}','undated-offer',1,${time(12)},'tool_result','[Skill file: /offered-guide/SKILL.md]','fixture.jsonl',2,'revised'),
      ('${h}','undated-offer',1,${time(14)},'tool_result','[Skill file: /comparison-guide/SKILL.md]','fixture.jsonl',3,'comparison'),
      ('${h}','dated-offer',1,${time(14)},'tool_result','[Skill file: /comparison-guide/SKILL.md]','fixture.jsonl',3,'comparison'))`,
    "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String), raw_file String',
      ('${h}',4,'replaced-file',NULL,'fixture.jsonl'))`,
    "events.session_invalidations": `values('host String, session_id String, at DateTime64(3)',
      ('${h}','undated-invalidated',${cutoff}))`,
    "events.session_batches": `values('host String, batch Int32, session_id String',
      ('${h}',1,'undated-pending'), ('${h}',1,'replaced-child'), ('${h}',1,'ancestry-node'),
      ('${heldHost}',1,'held'))`,
    "transcripts.system_prompts": `values('host String, session_id String, raw_file String, entry_id String, ts Nullable(DateTime64(3)), kind String, block_index Int32, payload String, batch Int32',
      ('${h}','undated-offer','fixture.jsonl','prompt',${time(from - 1)},'system-prompt',0,${offer("offered-guide")},1),
      ('${h}','dated-offer','fixture.jsonl','prompt',${time(from - 1)},'system-prompt',0,${offer("offered-guide")},1),
      ('${h}','offer-edges','fixture.jsonl','prompt',${time(from - 1)},'system-prompt',0,${offer("pre-window")},1),
      ('${h}','offer-edges','fixture.jsonl','prompt',${time(from)},'system-prompt',1,${offer("from-edge")},1),
      ('${h}','offer-edges','fixture.jsonl','prompt',${time(to - 1)},'system-prompt',2,${offer("right-inside")},1),
      ('${h}','offer-edges','fixture.jsonl','prompt',${time(to)},'system-prompt',3,${offer("right-edge")},1),
      ('${h}','offer-edges','fixture.jsonl','prompt',NULL,'system-prompt',4,'<skills>',1),
      ('${h}','undated-prompt','fixture.jsonl','prompt',${time(from)},'system-prompt',0,${offer("known-capture")},1),
      ('${h}','undated-prompt','fixture.jsonl','prompt',NULL,'system-prompt',1,${offer("unplaced-capture")},1))`,
    "events.issue_sessions": `values('issue_key String, host String, session_id String, parent_session Nullable(String), role String, started_at Nullable(DateTime64(3)), is_deleted UInt8, version UInt64',
      ('DEMO-6','${h}','retained-link','issue-parent','tester',${time(10)},0,${publishedVersion - 1}),
      ('DEMO-6','${h}','retained-link','other-parent','reviewer',${time(10)},0,${publishedVersion}),
      ('DEMO-6','${h}','stable-link','issue-parent','tester',${time(10)},0,${publishedVersion - 1}),
      ('DEMO-6','${h}','deleted-link','issue-parent','tester',${time(10)},0,${publishedVersion - 2}),
      ('DEMO-6','${h}','deleted-link','issue-parent','tester',${time(10)},1,${publishedVersion - 1}))`,
  };
  let retainOlder = true;
  const store: StoreReader = async function* (sql, params, decode) {
    const sessions = `values('host String, session_id String, batch Int32, parent_session Nullable(String), role Nullable(String), started_at DateTime64(3)',
      ('${h}','silent',1,NULL,NULL,${time(10)}),
      ('${h}','append-only',1,NULL,NULL,${time(10)}),
      ('${h}','earlier-call',1,NULL,NULL,${time(-1)}),
      ('${h}','replaced-file',1,NULL,NULL,${time(10)}),
      ('${h}','undated-call',1,NULL,NULL,${time(10)}),
      ('${h}','undated-pending',1,NULL,NULL,${time(10)}),
      ('${h}','undated-invalidated',1,NULL,NULL,${time(10)}),
      ('${h}','committed-at-end',1,NULL,NULL,${time(10)}),
      ('${h}','dated-over-undated',1,NULL,NULL,${time(10)}),
      ('${h}','undated-offer',1,NULL,NULL,${time(10)}),
      ('${h}','dated-offer',1,NULL,NULL,${time(10)}),
      ('${h}','offer-edges',1,NULL,NULL,${time(10)}),
      ('${h}','undated-prompt',1,NULL,NULL,${time(10)}),
      ('${other}','wrong-host',1,NULL,NULL,${time(10)}),
      ('${heldHost}','held',2,NULL,NULL,${time(10)}),
      ('${h}','uncommitted',3,NULL,NULL,${time(10)}),
      ('${h}','mixed-parent',1,NULL,NULL,${time(10)}),
      ('${h}','confirmed-child',1,'mixed-parent','tester',${time(12)}),
      ('${h}','loading-child',2,'mixed-parent','reviewer',${time(13)}),
      ('${h}','ancestry-node',1,'committed-anchor','tester',${time(12)}),
      ('${h}','ancestry-node',2,'pending-anchor','reviewer',${time(13)}),
      ('${other}','ancestry-node',1,'foreign-anchor','reviewer',${time(13)}),
      ('${h}','ancestry-at-end',1,'committed-anchor','tester',${time(to)}),
      ('${h}','ancestry-pending-only',2,'committed-anchor','tester',${time(12)}),
      ('${h}','replacement-parent',1,NULL,NULL,${time(10)}),
      ('${h}','replaced-child',2,'replacement-parent','reviewer',${time(14)}),
      ('${other}','other-host-child',2,'replacement-parent','reviewer',${time(10)}),
      ('${h}','out-of-window-child',3,'replacement-parent','reviewer',${time(120_000)})${
        retainOlder
          ? `, ('${heldHost}','held',1,NULL,NULL,${time(10)}),
               ('${h}','replaced-child',1,'replacement-parent','tester',${time(14)})`
          : ""
      })`;
    const bindings = Object.entries(params).map(([name, value]): [string, string] => [
      name,
      String(value),
    ]);
    const result = await read(
      fixtureQuery(sql, bindings, { ...relations, "transcripts.sessions": sessions })
    );
    for (const line of result.trim().split("\n")) {
      if (line) yield decode(JSON.parse(line));
    }
  };
  const selection = { ...sqlCut, host: h, issue: "" };
  const signal = new AbortController().signal;
  for (const [session, count, reason] of [
    ["silent", 0, undefined],
    ["wrong-host", null, "skill transcript absent"],
    ["uncommitted", null, "skill transcript loading"],
  ] as const) {
    const evidence = await readSessionSkills(store, { ...selection, session }, signal);
    assert.equal(evidence.sessions[0].callsObserved, count, session);
    assert.equal(evidence.transcriptIssue?.source, reason, session);
  }
  for (const [session, period, count, reason] of [
    ["append-only", "window", null, "skill transcript loading"],
    ["earlier-call", "before", 1, undefined],
    ["earlier-call", "window", 0, undefined],
    ["replaced-file", "window", 0, undefined],
  ] as const) {
    const evidence = await readSessionSkills(store, { ...selection, session }, signal, period);
    assert.equal(evidence.sessions[0].callsObserved, count, `${session}/${period}`);
    assert.equal(evidence.transcriptIssue?.source, reason, `${session}/${period}`);
  }
  for (const period of ["all", "window", "before"] as const) {
    for (const session of ["undated-call", "undated-pending"]) {
      const evidence = await readSessionSkills(store, { ...selection, session }, signal, period);
      assert.equal(evidence.sessions[0].callsObserved, null, `${session}/${period}`);
      assert.equal(
        evidence.transcriptIssue?.source,
        "skill call time unknown",
        `${session}/${period}`
      );
      assert.match(evidence.transcriptIssue?.detail ?? "", /\S/, `${session}/${period}`);
      assert.equal(evidence.sessions[0].appended, undefined, `${session}/${period}`);
    }
    const end = await readSessionSkills(
      store,
      { ...selection, session: "committed-at-end" },
      signal,
      period
    );
    assert.equal(end.sessions[0].callsObserved, 0, `committed-at-end/${period}`);
    assert.equal(end.transcriptIssue, undefined, `committed-at-end/${period}`);
  }
  const revised = await readSessionSkills(
    store,
    { ...selection, session: "dated-over-undated" },
    signal
  );
  assert.equal(revised.sessions[0].callsObserved, 1);
  assert.equal(revised.transcriptIssue, undefined);
  const invalidated = await readSessionSkills(
    store,
    { ...selection, session: "undated-invalidated" },
    signal
  );
  assert.equal(invalidated.sessions[0].callsObserved, null);
  assert.equal(invalidated.transcriptIssue?.source, "skill transcript changed");

  for (const [session, count, state] of [
    ["undated-offer", null, "unknown"],
    ["dated-offer", 1, "not_observed"],
  ] as const) {
    const evidence = await readSessionSkills(store, { ...selection, session }, signal);
    const [{ callsObserved, reads, offered, earlierReads }] = evidence.sessions;
    assert.deepEqual(
      reads.map(({ name, state }) => [name, state]),
      [["comparison-guide", "loaded"]],
      session
    );
    assert.deepEqual(earlierReads, [], session);
    assert.equal(callsObserved, count, session);
    assert.equal(
      evidence.transcriptIssue?.source,
      count === null ? "skill call time unknown" : undefined,
      session
    );
    assert.deepEqual(offered, ["offered-guide"], session);
    assert(offered);
    assert.deepEqual(
      unmatchedSkillOffers(offered, reads, callsObserved !== null),
      [{ name: "offered-guide", state }],
      session
    );
  }

  for (const period of ["all", "window", "before"] as const) {
    const edges = await readSessionSkills(
      store,
      { ...selection, session: "offer-edges" },
      signal,
      period
    );
    assert.equal(edges.sessions[0].callsObserved, period === "before" ? 1 : 2, period);
    assert.deepEqual(
      edges.sessions[0].offered,
      period === "before" ? null : ["from-edge", "pre-window", "right-inside"],
      period
    );
  }
  const undatedPrompt = await readSessionSkills(
    store,
    { ...selection, session: "undated-prompt" },
    signal,
    "window"
  );
  assert.equal(undatedPrompt.sessions[0].callsObserved, 0);
  assert.equal(undatedPrompt.transcriptIssue, undefined);
  assert.equal(undatedPrompt.sessions[0].offered, null);
  for (const retain of [true, false]) {
    retainOlder = retain;
    const evidence = await readSessionSkills(
      store,
      { ...selection, host: heldHost, session: "held" },
      signal
    );
    assert.equal(evidence.sessions[0].callsObserved, null);
    assert.equal(evidence.transcriptIssue?.source, "skill transcript loading");
    assert.deepEqual(
      evidence.sessions[0].reads.map(({ name, state }) => [name, state]),
      [["fixture", "loaded"]]
    );
    const page = await readSkillSubagents(
      store,
      { ...selection, session: "replacement-parent", child: "", limit: 20, offset: 0 },
      signal
    );
    assert.equal(page.total, retain ? 1 : 0);
    assert.equal(page.loading, false);
    assert.equal(page.replaced, !retain);
    assert.deepEqual(
      page.rows.map(({ sessionId, role }) => [sessionId, role]),
      retain ? [["replaced-child", "tester"]] : []
    );
    assert.equal(page.transcriptIssue, null);
  }
  const committed = await readSessionSkills(
    store,
    { ...selection, host: heldHost, session: "held", observedAt: selection.observedAt + 1 },
    signal
  );
  assert.equal(committed.sessions[0].callsObserved, 1);
  assert.equal(committed.transcriptIssue, undefined);
  const mixed = await readSkillSubagents(
    store,
    { ...selection, session: "mixed-parent", child: "", limit: 20, offset: 0 },
    signal
  );
  assert.equal(mixed.total, 1);
  assert.equal(mixed.loading, true);
  assert.deepEqual(
    mixed.rows.map(({ sessionId }) => sessionId),
    ["confirmed-child"]
  );
  const issueChildren = {
    ...selection,
    issue: "DEMO-6",
    session: "issue-parent",
    child: "",
    limit: 20,
  };
  const first = await readSkillSubagents(store, { ...issueChildren, offset: 0 }, signal);
  assert.deepEqual(
    first.rows.map(({ sessionId, role }) => [sessionId, role]),
    [["stable-link", "tester"]]
  );
  assert.equal(first.total, 1);
  assert.equal(first.replaced, true);
  const pastEnd = await readSkillSubagents(store, { ...issueChildren, offset: 20 }, signal);
  assert.deepEqual(pastEnd.rows, []);
  assert.equal(pastEnd.total, 1);
  assert.equal(pastEnd.replaced, true);
  for (const [host, issue, child, parent] of [
    [h, "", "ancestry-node", "committed-anchor"],
    [other, "", "ancestry-node", "foreign-anchor"],
    [h, "", "ancestry-at-end", null],
    [h, "", "ancestry-pending-only", null],
    [h, "DEMO-6", "retained-link", null],
    [h, "DEMO-6", "stable-link", "issue-parent"],
    [h, "DEMO-6", "deleted-link", null],
  ] as const) {
    const parentId = await readSkillParent(store, { ...selection, host, issue, child }, signal);
    assert.equal(parentId, parent, `${host}/${issue}/${child}`);
  }
  console.log("skill transcript control: host, cutoff, retained reads, and child pages");
}

if (import.meta.main) {
  const tq = Bun.which("tq");
  assert(tq, "Install tq to run the synthetic SQL controls");
  await verifySkillTranscriptCoverage((query) => readClickHouse(tq, query));
  const names = new Set<string>([
    ...Object.values(queries),
    experimentMembershipQuery({ ...sqlCut, previous: null }, undefined).sql,
    experimentMembershipQuery({ ...sqlCut, previous: null }, { host: legacyHost, root: legacyRoot })
      .sql,
    labelMembershipQuery({ ...sqlCut, previous: null }).sql,
  ]);
  const recording = recordSql((sql, params) => {
    assert(names.has(sql), "The synthetic recorder accepts only emitted Activity source SQL");
    return readClickHouse(tq, fixtureQuery(sql, params));
  });
  const versionRows = readClickHouse(
    tq,
    fixtureQuery(
      `SELECT session_id, worker_role, is_deleted, found_by FROM events.issue_sessions
       WHERE (issue_key = 'DEMO-1' AND host = '${h}' AND session_id IN ('${s}', 'deleted'))
          OR (issue_key = 'DEMO-007' AND host = 'fixture-unverified')
          OR (issue_key = 'DEMO-1' AND host = '' AND session_id = '${hostlessSession}')
       ORDER BY session_id, version`,
      []
    )
  )
    .trim()
    .split("\n")
    .map((row) => JSON.parse(row));
  assert.deepEqual(versionRows, [
    { session_id: "deleted", worker_role: "", is_deleted: 0, found_by: "title" },
    { session_id: "deleted", worker_role: "", is_deleted: 1, found_by: "title" },
    { session_id: hostlessSession, worker_role: "", is_deleted: 0, found_by: "claim" },
    { session_id: "malformed-link", worker_role: "", is_deleted: 0, found_by: "title" },
    { session_id: "same-id", worker_role: "obsolete", is_deleted: 0, found_by: "title" },
    { session_id: "same-id", worker_role: "worker", is_deleted: 0, found_by: "parent" },
  ]);
  console.log(
    "raw membership control: contradictory live revisions, a tombstone, a malformed key and a hostless claim"
  );

  const visitRelations = {
    "events.stage_visits_public": `values('issue_key String, vid String, stage String, started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3)), session String, sessions Array(String)',
      ('DEMO-1','step/visit','reviewer',${time(10)},${time(700)},'visit-only',['${s}','missing-host']),
      ('DEMO-1','check/test','tester',${time(10)},${time(700)},'check-only',[]),
      ('DEMO-2','step/other','planner',${time(10)},${time(700)},'check-only',[]))`,
    "transcripts.sessions": `values('host String, session_id String, batch Int32, title Nullable(String), cwd Nullable(String), path Nullable(String), role Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3))',
      ('${h}','visit-only',1,'Visit only',NULL,NULL,NULL,${time(10)},${time(700)}),
      ('${other}','visit-only',2,'Same ID on another host',NULL,NULL,NULL,${time(10)},${time(700)}),
      ('${h}','check-only',1,'Check only',NULL,NULL,NULL,${time(10)},${time(700)}),
      ('${h}','${s}',1,'Mapped',NULL,NULL,NULL,${time(10)},${time(700)}))`,
    "events.issue_sessions": `values('issue_key String, host String, session_id String, is_deleted UInt8, version UInt64',
      ('DEMO-1','${h}','${s}',0,${sqlCut.observedAt * 1000 - 1}),
      ('DEMO-1','${h}','${s}',1,${sqlCut.observedAt * 1000}))`,
  };
  const visitMembers = readClickHouse(
    tq,
    fixtureQuery(
      workflowSkillSessionsQuery,
      [
        ["issue", "DEMO-1"],
        ["host", ""],
        ["session", ""],
        ["limit", "10"],
        ["from", String(sqlCut.from)],
        ["to", String(sqlCut.to)],
        ["observedAt", String(sqlCut.observedAt)],
      ],
      visitRelations
    )
  )
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  assert.deepEqual(
    visitMembers
      .filter((row) => row.sessionId === "visit-only")
      .map(({ host, role }) => [host, role]),
    [
      [h, "reviewer"],
      [other, "reviewer"],
    ].sort(([a], [b]) => String(a).localeCompare(String(b)))
  );
  assert(!visitMembers.some((row) => row.sessionId === s));
  assert(
    !visitMembers.some((row) => row.sessionId === "check-only" || row.sessionId === "missing-host")
  );
  console.log("workflow visit control: two host-qualified transcripts without mapped rows");

  const evidenceFields =
    "host String, session_id String, call_id String, raw_file String, tool Nullable(String), command Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3)), is_error Nullable(Bool), exit_code Nullable(Int32), is_async Nullable(Bool), result_line Nullable(Int64), batch Int32, rev Int64";
  const evidenceCalls = [
    ["launch", "cat skills/launch/SKILL.md", 20, true, 1],
    ["completed", "cat skills/completed/SKILL.md", 30, true, 2],
    ["missing", "cat skills/missing/SKILL.md", 20, false, 3],
    ["bundle", "cat skills/{a,b}/SKILL.md", 20, false, 4],
    ["uncaptured", "cat skills/{a,b}/SKILL.md", 20, false, 5],
    ["clean", "cat skills/clean/SKILL.md", 20, false, 6],
    ["unknown-line", "cat skills/missing/SKILL.md", 20, false, null],
    ["native-list", JSON.stringify({ path: "skill://a;skill://b;skill://c" }), 20, false, 8],
    [
      "native-reference",
      JSON.stringify({ path: "skill://other/references/review/SKILL.md;skill://review" }),
      20,
      false,
      9,
    ],
    [
      "native-spaced-path",
      JSON.stringify({ path: "repo with spaces/skills/a/SKILL.md;skills/b/SKILL.md" }),
      20,
      false,
      10,
    ],
    [
      "native-encoded-reference",
      JSON.stringify({ path: "skill://other/%72eferences/review/SKILL.md;skill://review" }),
      20,
      false,
      11,
    ],
    [
      "native-encoded-and-main",
      JSON.stringify({ path: "skill://other/references%2F./review/%53KILL.md;skill://review" }),
      20,
      false,
      12,
    ],
    [
      "native-link-only",
      JSON.stringify({ path: "skill://other/links/document;skill://review" }),
      20,
      false,
      13,
    ],
    [
      "native-link-and-main",
      JSON.stringify({ path: "skill://other/links/document;skill://review" }),
      20,
      false,
      14,
    ],
  ] as const;
  const callValues = `values(${quote(evidenceFields)},${evidenceCalls
    .map(
      ([id, command, end, background, line]) =>
        `('${h}','${s}','${id}','fixture.jsonl','${id.startsWith("native-") ? "read" : "exec_command"}',${quote(command)},${time(10)},${time(end)},false,0,${background},${line ?? "NULL"},1,1)`
    )
    .join(",")})`;
  const resultValues = `values('host String, session_id String, tool_call_id Nullable(String), raw_file String, raw_line Int64, ts Nullable(DateTime64(3)), kind String, text String, batch Int32',
    ('${h}','${s}','launch','fixture.jsonl',1,${time(20)},'tool_result','Backgrounded as job bg_1',1),
    ('${h}','${s}','completed','fixture.jsonl',2,${time(20)},'tool_result','Backgrounded as job bg_2',1),
    ('${h}','${s}','missing','fixture.jsonl',3,${time(20)},'tool_result','cat: skills/missing/SKILL.md: No such file or directory',1),
    ('${h}','${s}','bundle','fixture.jsonl',4,${time(20)},'tool_result',${quote("# First file\ncat: skills/b/SKILL.md: No such file or directory")},1),
    ('${other}','${s}','uncaptured','fixture.jsonl',5,${time(20)},'tool_result','# Wrong host',2),
    ('${h}','${s}','uncaptured','other-file.jsonl',5,${time(20)},'tool_result','# Wrong file',1),
    ('${h}','${s}','uncaptured','fixture.jsonl',12,${time(20)},'tool_result','# Wrong line',1),
    ('${h}','${s}','clean','fixture.jsonl',6,${time(20)},'tool_result',${quote("# Skill\nExample: Error: ENOENT: no such file or directory")},1),
    ('${h}','${s}','unknown-line','fixture.jsonl',7,${time(20)},'tool_result','Error: ENOENT: no such file or directory',1),
    ('${h}','${s}','native-list','fixture.jsonl',8,${time(20)},'tool_result',${quote("Note: interpreted as 3 paths: skill://a, skill://b, skill://c\n\n[Skill file: /skills/a/SKILL.md]\n# First guide\n\n[Could not read skill://b: No such file or directory]")},1),
    ('${h}','${s}','native-reference','fixture.jsonl',9,${time(20)},'tool_result',${quote("Note: interpreted as 2 paths: skill://other/references/review/SKILL.md, skill://review\n\n[Skill file: /skills/other/references/review/SKILL.md]\n[remaining result truncated]")},1),
    ('${h}','${s}','native-spaced-path','fixture.jsonl',10,${time(20)},'tool_result',${quote("Note: interpreted as 2 paths: repo with spaces/skills/a/SKILL.md, skills/b/SKILL.md\n\n[spaces/skills/a/SKILL.md#ABCD]\nWrong file\n\n[skills/b/SKILL.md#BCDE]\nSecond")},1),
    ('${h}','${s}','native-encoded-reference','fixture.jsonl',11,${time(20)},'tool_result',${quote("Note: interpreted as 2 paths: skill://other/%72eferences/review/SKILL.md, skill://review\n\n[Skill file: /skills/other/references/review/SKILL.md]\n[remaining result truncated]")},1),
    ('${h}','${s}','native-encoded-and-main','fixture.jsonl',12,${time(20)},'tool_result',${quote("Note: interpreted as 2 paths: skill://other/references%2F./review/%53KILL.md, skill://review\n\n[Skill file: /skills/other/references/review/SKILL.md]\nReference\n\n[Skill file: /skills/review/SKILL.md]\nGuide")},1),
    ('${h}','${s}','native-link-only','fixture.jsonl',13,${time(20)},'tool_result',${quote("Note: interpreted as 2 paths: skill://other/links/document, skill://review\n\n[Skill file: /plugins/pkg/other/references/review/SKILL.md]\nReference")},1),
    ('${h}','${s}','native-link-and-main','fixture.jsonl',14,${time(20)},'tool_result',${quote("Note: interpreted as 2 paths: skill://other/links/document, skill://review\n\n[Skill file: /plugins/pkg/other/references/review/SKILL.md]\nReference\n\n[Skill file: /plugins/pkg/other/references/review/SKILL.md]\nGuide")},1))`;
  const evidenceRows = readClickHouse(
    tq,
    fixtureQuery(
      skillCallsQuery,
      [
        ["host", h],
        ["session", s],
        ["from", String(sqlCut.from)],
        ["to", String(sqlCut.to)],
        ["observedAt", String(sqlCut.observedAt)],
      ],
      {
        "transcripts.calls": callValues,
        "transcripts.tool_calls": callValues,
        "transcripts.messages": resultValues,
        "transcripts.resets":
          "values('host String, batch Int32, session_id String, scope Nullable(String), raw_file String', ('unselected',1,'other',NULL,'other.jsonl'))",
        "transcripts.system_prompts":
          "values('host String, session_id String, raw_file String, entry_id String, ts Nullable(DateTime64(3)), kind String, block_index Int32, payload String, batch Int32', ('unselected','other','other.jsonl','prompt',NULL,'none',0,'',1))",
      }
    )
  )
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
  assert.equal(evidenceRows.length, 2);
  assert.equal(evidenceRows.find(({ transcript }) => transcript === "present")?.sessionId, s);
  const callRows = evidenceRows.filter(({ candidates }) => candidates.length > 0);
  assert.equal(callRows.length, 1);
  const evidenceStates = Object.fromEntries(
    callRows[0].candidates.map(
      ([
        id,
        _at,
        tool,
        command,
        ended,
        is_error,
        exit_code,
        isAsync,
        resultAt,
        resultKind,
        loaded,
        failed,
        listHash,
      ]: [
        string,
        string,
        string,
        string,
        string | null,
        boolean | null,
        number | null,
        boolean | null,
        string | null,
        "output" | "file-error" | "launch" | null,
        string[],
        string[],
        string,
      ]) => [
        id,
        parseSkillLoads({
          tool,
          command,
          ended_at: ended === null ? null : new Date(Number(ended)).toISOString(),
          is_error,
          exit_code,
          isAsync,
          resultAt: resultAt === null ? null : Number(resultAt),
          resultKind,
          ...(listHash ? { members: { listHash, loaded, failed } } : {}),
        }).map(({ state }) => state),
      ]
    )
  );
  assert.deepEqual(evidenceStates, {
    launch: ["unknown"],
    completed: ["loaded"],
    missing: ["failed"],
    bundle: ["unknown", "unknown"],
    uncaptured: ["unknown", "unknown"],
    clean: ["loaded"],
    "unknown-line": ["failed"],
    "native-list": ["loaded", "failed", "unknown"],
    "native-reference": ["unknown"],
    "native-spaced-path": ["unknown", "loaded"],
    "native-encoded-reference": ["unknown"],
    "native-encoded-and-main": ["loaded"],
    "native-link-only": ["unknown"],
    "native-link-and-main": ["loaded"],
  });
  assert(!JSON.stringify(evidenceRows).includes("No such file or directory"));
  console.log(
    "skill result control: original async receipts, false success flags, and wrong host, file and line"
  );

  const historicalCalls = `values(${quote(evidenceFields)},
    ('${h}','${s}','before','retained.jsonl','read','{"path":"skill://retained"}',${time(-10)},${time(-9)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','reset','replaced.jsonl','read','{"path":"skill://reset"}',${time(-10)},${time(-9)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','late','retained.jsonl','read','{"path":"skill://late"}',${time(-10)},${time(-9)},false,NULL,false,NULL,3,1),
    ('${h}','${s}','left-boundary','retained.jsonl','read','{"path":"skill://left"}',${time(0)},${time(1)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','right-boundary','retained.jsonl','read','{"path":"skill://right"}',${time(120_000)},${time(120_001)},false,NULL,false,NULL,1,1))`;
  const historicalRelations = {
    "transcripts.calls": historicalCalls,
    "transcripts.tool_calls": historicalCalls,
    "transcripts.messages": resultValues,
    "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String), raw_file String', ('${h}',2,'${s}',NULL,'replaced.jsonl'))`,
    "transcripts.system_prompts":
      "values('host String, session_id String, raw_file String, entry_id String, ts Nullable(DateTime64(3)), kind String, block_index Int32, payload String, batch Int32', ('unselected','other','other.jsonl','prompt',NULL,'none',0,'',1))",
    "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3)', ('${h}',1,${time(1)}),('${h}',2,${time(2)}),('${h}',3,${time(10_000_000)}))`,
  };
  for (const [query, expected, appended] of [
    [skillPriorCallsQuery, "before", 1],
    [skillCallsQuery, "left-boundary", 0],
  ] as const) {
    const result: {
      sessionId: string;
      candidates: [string, ...unknown[]][];
      appended: number;
      transcript: string | null;
    }[] = readClickHouse(
      tq,
      fixtureQuery(
        query,
        [
          ["host", h],
          ["session", s],
          ["from", String(at)],
          ["to", String(at + 120_000)],
          ["observedAt", String(sqlCut.observedAt)],
        ],
        historicalRelations
      )
    )
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    assert.equal(result.length, 2);
    assert.equal(result.find(({ transcript }) => transcript === "present")?.sessionId, s);
    const reads = result.filter(({ candidates }) => candidates.length > 0);
    assert.equal(reads.length, 1);
    const [row] = reads;
    assert(row);
    assert.deepEqual(
      row.candidates.map(([id]) => id),
      [expected]
    );
    assert.equal(row.appended, appended);
  }
  console.log(
    "skill history control: retained earlier read, committed reset, late batch and both window boundaries"
  );

  // The claim-period read on ClickHouse, with the columns the store adds: a root claim row
  // keeps the session's span in started_at and ended_at, and each claim in claim_periods.
  const claimRelations = {
    "system.columns": `values('database String, table String, name String',
      ('events','issue_sessions','claim_periods'))`,
    "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(3), ended_at Nullable(DateTime64(3)), found_by String, worker_role String, role String, is_deleted UInt8, version UInt64, claim_periods Array(Tuple(event_id UInt64, claimed_at DateTime64(6, \\'UTC\\'), released_at Nullable(DateTime64(6, \\'UTC\\'))))',
      ('DEMO-5','${h}','claimer-5',${time(10)},${time(5000)},'claim','','worker',0,1,[(11,${time(20)},${time(40)}),(12,${time(60)},NULL)]),
      ('DEMO-5','${h}','titled-5',${time(10)},${time(5000)},'title','','worker',0,1,[]),
      ('DEMO-5','${h}','handoff-5',${time(10)},${time(5000)},'handoff','','worker',0,1,[]),
      ('DEMO-5','${h}','periods-5',${time(10)},${time(5000)},'','','worker',0,1,[(13,${time(80)},NULL)]))`,
  };
  const claimStore = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      assert(names.has(sql), "The claim control accepts only emitted Activity source SQL");
      form.delete("query");
      const params = Array.from(form, ([key, value]): [string, string] => [
        key.slice("param_".length),
        String(value),
      ]);
      return storeAnswer(readClickHouse(tq, fixtureQuery(sql, params, claimRelations)));
    },
  });
  try {
    const claimRows = await Array.fromAsync(
      createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: claimStore.url.href }).memberships(
        { ...sqlCut, previous: null, issueKeys: ["DEMO-5"] },
        AbortSignal.timeout(60_000)
      )
    );
    assert.deepEqual(
      claimRows.map(({ sessionId, evidence, claimPeriods }) => ({
        sessionId,
        evidence,
        claimPeriods,
      })),
      [
        {
          sessionId: "claimer-5",
          evidence: ["claim"],
          claimPeriods: [
            { from: at + 20, to: at + 40 },
            { from: at + 60, to: null },
          ],
        },
        // A kind this version does not name keeps the link and says "other"; a row whose claims
        // name it is a claim row even with no kind, so it belongs during its claim periods.
        { sessionId: "handoff-5", evidence: ["other"], claimPeriods: [] },
        {
          sessionId: "periods-5",
          evidence: ["claim"],
          claimPeriods: [{ from: at + 80, to: null }],
        },
        { sessionId: "titled-5", evidence: ["title"], claimPeriods: [] },
      ]
    );
  } finally {
    await claimStore.stop(true);
  }
  console.log(
    "claim-period control: a root claim row's two claims, one still open, an unnamed kind, and a row with claims and no kind, from ClickHouse"
  );

  // Two labels whose launches share one repository folder. Each label keeps only its own issues'
  // ties. A session of the same folder on an unlabelled issue, an issue whose newest snapshot
  // dropped the label, a label added after the observation and a label that breaks the ID rule
  // give no row. The working-folder rule, run on the same rows, mixes the two labels.
  const shared = "/workspaces/acme/shared";
  const tie = (issue: string, session: string, foundBy: string) =>
    `('${issue}','${h}','${session}',${time(10)},${time(5000)},'${foundBy}','worker','',0,1)`;
  const snapshot = (issue: string, event: number, written: number, labels: string[]) =>
    `('${issue}','ACME',${event},'issue.updated','','user',${time(written)},${time(written)},${json({ title: issue, status: "todo", labels })})`;
  const labelRelations = {
    "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(3), ended_at Nullable(DateTime64(3)), found_by String, worker_role String, role String, is_deleted UInt8, version UInt64',
      ${tie("ACME-1", "a-root", "cwd")}, ${tie("ACME-1", "a-sub", "parent")}, ${tie("ACME-1", "a-twice", "cwd")},
      ${tie("ACME-7", "a-twice", "title")}, ${tie("ACME-2", "b-root", "cwd")}, ${tie("ACME-3", "unlabelled", "cwd")},
      ${tie("ACME-4", "dropped", "cwd")}, ${tie("ACME-5", "late-label", "cwd")}, ${tie("ACME-6", "bad-label", "cwd")})`,
    "transcripts.sessions": `values('host String, session_id String, batch Int32, title Nullable(String), cwd Nullable(String), path Nullable(String), role Nullable(String), started_at Nullable(DateTime64(3)), ended_at Nullable(DateTime64(3))',
      ${[
        ["a-root", "ACME-1"],
        ["a-sub", "ACME-1"],
        ["a-twice", "ACME-1"],
        ["b-root", "ACME-2"],
        ["unlabelled", "ACME-3"],
        ["dropped", "ACME-4"],
        ["late-label", "ACME-5"],
        ["bad-label", "ACME-6"],
      ]
        .map(
          ([session = "", issue = ""]) =>
            `('${h}','${session}',1,'Worker · ${issue}','${shared}/${issue.toLowerCase()}',NULL,NULL,${time(10)},${time(5000)})`
        )
        .join(", ")})`,
    "events.dispatch_events_public": `values('issue_key String, project String, event_id UInt64, type String, actor_id String, actor_kind String, issued_at DateTime64(3), written_at DateTime64(3), payload String',
      ${snapshot("ACME-1", 1, -10, ["experiment:exp-a", "type:proof"])}, ${snapshot("ACME-7", 2, -10, ["experiment:exp-a"])},
      ${snapshot("ACME-2", 3, -10, ["experiment:exp-b"])}, ${snapshot("ACME-3", 4, -10, ["type:proof"])},
      ${snapshot("ACME-4", 5, -10, ["experiment:exp-a"])}, ${snapshot("ACME-4", 6, 20, [])},
      ${snapshot("ACME-5", 7, -10, [])}, ('ACME-5','ACME',8,'issue.updated','','user',${time(20)},${time(130_500)},${json({ title: "ACME-5", labels: ["experiment:exp-a"] })}),
      ${snapshot("ACME-6", 9, -10, ["experiment:EXP-A"])})`,
  };
  const labelStore = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      assert(names.has(sql), "The label control accepts only emitted Activity source SQL");
      form.delete("query");
      const params = Array.from(form, ([key, value]): [string, string] => [
        key.slice("param_".length),
        String(value),
      ]);
      return storeAnswer(readClickHouse(tq, fixtureQuery(sql, params, labelRelations)));
    },
  });
  try {
    const labelRows = await Array.fromAsync(
      readLabelMemberships(
        createReader({ TRANSCRIPT_STORE_URL: labelStore.url.href }),
        { ...sqlCut, previous: null },
        AbortSignal.timeout(60_000)
      )
    );
    assert.deepEqual(
      labelRows.map(({ experimentId, sessionId, title, evidence }) => [
        experimentId,
        sessionId,
        title,
        evidence,
      ]),
      [
        ["ACME/experiment:exp-a", "a-root", "Worker · ACME-1", "issue_label"],
        ["ACME/experiment:exp-a", "a-sub", "Worker · ACME-1", "issue_label"],
        ["ACME/experiment:exp-a", "a-twice", "Worker · ACME-1", "issue_label"],
        ["ACME/experiment:exp-b", "b-root", "Worker · ACME-2", "issue_label"],
      ]
    );
    // The control: the deleted working-folder rule cannot tell the two labels apart.
    const folderRows = readClickHouse(
      tq,
      fixtureQuery(
        `SELECT DISTINCT session_id FROM transcripts.sessions
         WHERE startsWith(cwd, '${shared}/') ORDER BY session_id`,
        [],
        labelRelations
      )
    )
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line).session_id);
    assert.deepEqual(folderRows, [
      "a-root",
      "a-sub",
      "a-twice",
      "b-root",
      "bad-label",
      "dropped",
      "late-label",
      "unlabelled",
    ]);
  } finally {
    await labelStore.stop(true);
  }
  console.log(
    "label control: two labels in one repository folder, an unlabelled tie, a dropped, a late and an invalid label, from ClickHouse"
  );
  const { modernOnly, configured, afterCut } = await runSqlWorkload(recording.read);
  console.log(
    `Experiment members: ${modernOnly} published without legacy config, ${configured} published with it, ${afterCut} read after the observation cut`
  );
  await verifyRecoveryResets(recording.read);
  const rows = recording.recordings();
  console.log(
    `${rows.length} exact source requests: ClickHouse → reader → writer → Timeline and its summary`
  );
  if (process.env.ACTIVITY_RECORD_SYNTHETIC_SQL === "1") {
    await Bun.write(
      new URL("./testdata/recorded-sql.json", import.meta.url),
      `${JSON.stringify(rows, null, 2)}\n`
    );
  }
}
