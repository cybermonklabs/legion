import assert from "node:assert/strict";
import { unmatchedSkillOffers } from "../../shared/skills";
import {
  readSessionSkills,
  readSkillParent,
  readSkillSubagents,
  readWorkflowSkillSessions,
  skillCallsQuery,
  skillHistoryCallsQuery,
  skillPriorCallsQuery,
  transcriptSubagentsQuery,
  workflowSkillSessionsQuery,
} from "../surfaces/timeline/skills";
import {
  cutGuardStatements,
  cutHostsSql,
  cutSessionsSql,
  type OpenLoadWait,
  openLoadWait,
} from "./cut-guard";
import { experimentMembershipQuery } from "./experiments";
import { createSources } from "./index";
import { publicIssueTreeIssues, publicIssueTreeWitnesses } from "./issue-tree";
import {
  changedNamedTranscripts,
  readNamedMergeAuthority,
  readNamedMergeReceipts,
} from "./named-sessions";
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
  type ReadSql,
  recordSql,
  runSqlWorkload,
  s,
  sqlCut,
} from "./sql-workload";
import { HostCoverageError, type Param, SessionCoverageError, type StoreReader } from "./store";
import { storeAnswer } from "./store.fixture";
import type { MembershipRecord, ReadCut, RejectedLink, SessionKey, Sources } from "./types";

const time = (offset: number) => `fromUnixTimestamp64Milli(${at + offset}, 'UTC')`;
const json = (value: unknown) => quote(JSON.stringify(value));
function quote(value: string): string {
  return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
}
const modernRoot = "/linux-experiments/linux-experiments";
const namedReadCut = { from: at + 1_000_000, to: at + 1_001_000, observedAt: at + 1_002_000 };
const namedChangeSessions = [
  "10000000-0000-4000-8000-000000000001",
  "10000000-0000-4000-8000-000000000002",
  "10000000-0000-4000-8000-000000000003",
] as const;
const namedChangeRelations = {
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3), _block_number UInt64',
    ${namedChangeSessions
      .map((id, i) => `('${h}','${id}',${time(namedReadCut.observedAt - at - 1 + i)},${i + 1})`)
      .join(",")})`,
};
const namedTitleOffset = 3_000_000;
const namedTitleCut = {
  from: at + namedTitleOffset,
  to: at + namedTitleOffset + 1000,
  observedAt: at + namedTitleOffset + 2000,
};
const namedTitleProjects = ["MAPLE-CORE", "ORCHID", "PINE", "REED", "STONE"] as const;
const namedTitleRelations = {
  "events.github_deliveries_public": `values('kind String, action String, repository String, number UInt64, received_at DateTime64(3), written_at DateTime64(3), payload String',
    ${[
      [
        5,
        "Backfill (maple-core-12); ORCHID-9/orchid-9 _PINE-3 PINE-4_ -REED-4 REED-5- and cedar-7",
      ],
      [6, "Follow up on orchid-10"],
      [7, "Ignore -REED-4"],
    ]
      .map(
        ([number, title]) =>
          `('pr','closed','example/parser',${number},${time(namedTitleOffset + 30)},${time(namedTitleOffset + 40)},${json(
            {
              title,
              merged: "true",
              merged_at: new Date(namedTitleCut.from + 20).toISOString(),
              merge_commit_sha: "a".repeat(40),
            }
          )})`
      )
      .join(",")})`,
  "events.issue_pull_requests_public": `values('issue_key String, project String, repo String, number UInt64, merged_at DateTime64(3)',
    ('STONE-2','STONE','example/parser',5,${time(namedTitleOffset + 20)}))`,
  "events.issue_lives_public": `values('project String, issue_key String',
    ('MAPLE-CORE','MAPLE-CORE-12'), ('ORCHID','ORCHID-9'), ('ORCHID','ORCHID-10'), ('PINE','PINE-3'),
    ('PINE','PINE-4'), ('REED','REED-4'), ('REED','REED-5'), ('CEDAR','CEDAR-7'))`,
};
const issueTreeCut = at + 1_500_000;
const issueTreeRelations = {
  "events.issue_lives_public": `values('project String, issue_key String, filed_at DateTime64(3)',
    ('ORCHID','ORCHID-9',${time(issueTreeCut - at - 1)}),
    ('ORCHID','ORCHID-1',${time(issueTreeCut - at)}),
    ('MAPLE','MAPLE-1',${time(issueTreeCut - at)}),
    ('OTHER','OTHER-1',${time(issueTreeCut - at - 1)}))`,
};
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
    ('${h}','old-comment',1,NULL,NULL,NULL,NULL,NULL,NULL),
    ('${h}','stale-link',0,NULL,'/legion/workspaces/example/job/demo-6',NULL,NULL,${time(-100)},${time(2000)}),
    ('${h}','stale-link',1,'Legion worker · DEMO-6',NULL,NULL,NULL,${time(-100)},${time(3000)}),
    ('fixture-late','late-batch',1,'Legion worker · DEMO-6',NULL,NULL,NULL,${time(-100)},${time(3000)}),
    ('${other}','${s}',1,NULL,'/legion/workspaces/example/job/demo-2',NULL,NULL,${time(1002)},${time(1997)}),
    ('uncovered','farm',1,NULL,'/example/agents/farm/demo-1-implementer',NULL,NULL,${time(11)},NULL),
    ('${experimentHost}','${experimentSession}',1,'',NULL,'${modernRoot}/${experimentId}/omp/run.jsonl','${experimentRole}',${time(59_000)},${time(61_000)}),
    ('${experimentHost}','${experimentSession}',3,'Replacement title',NULL,'${modernRoot}/fixture-renamed/omp/run.jsonl','new-role',${time(59_100)},NULL),
    ('${experimentHost}','${experimentSession}',4,NULL,NULL,'${modernRoot}/fixture-pending/omp/run.jsonl',NULL,${time(59_200)},${time(170_000)}),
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
    ('uncovered',0,${time(1)},43),('uncovered',1,${time(500_000)},97),('fixture-held',2,${time(500_000)},96),
    ('fixture-loading',0,${time(1)},44),
    ('${experimentHost}',1,${time(60_100)},80),('${experimentHost}',2,${time(125_000)},81),
    ('${experimentHost}',3,${time(130_000)},82),('${legacyHost}',1,${time(60_100)},83),('',1,${time(200)},90))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${h}',2,'reset',NULL), ('${h}',2,'${s}','usage'), ('${other}',1,'future-reset',NULL))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('${h}',1,'${s}'), ('${h}',1,'old-comment'), ('${h}',2,'old-comment'), ('${h}',3,'old-comment'),
    ('${h}',2,'corrected'), ('${h}',2,'${s}'), ('${h}',3,'${s}'), ('${other}',1,'future'), ('${other}',1,'${s}'),
    ('fixture-held',2,'loading-session'),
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
    ('${h}',2,${time(124_000)}), ('uncovered',1,${time(2)}), ('fixture-held',2,${time(119_500)}),
    ('fixture-loading',1,${time(2)}))`,
  "transcripts.messages": `(SELECT *, toInt64(lengthUTF8(text)) AS text_chars, toLowCardinality('line') AS text_source
   FROM values('host String, session_id String, batch Int32, seq Int64, ts Nullable(DateTime64(3)), role String, kind String, text String, raw_file String, raw_line Int64, source_entry_id Nullable(String), source_entry_row Nullable(Int64)',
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
    ('','${hostlessSession}',1,1,${time(20)},'assistant','assistant','Hostless activity must not publish','sample.jsonl',1,NULL,NULL)))`,
  "transcripts.calls": `values('host String, session_id String, batch Int32, call_id String, started_at Nullable(DateTime64(3)), tool Nullable(String), intent Nullable(String), command Nullable(String), rev Int64',
    ('${h}','${s}',3,'call',${time(130_000)},'tool',NULL,'outside',1),
    ('${h}','late-tool',3,'late-call',${time(25)},'tool',NULL,'unobserved replacement',2),
    ('${experimentHost}','${experimentSession}',1,'run-call',${time(60_030)},'tool',NULL,'synthetic check',1))`,
  "events.session_intervals_epochs": `values('epoch UInt64, at DateTime64(3)', (6, ${time(-1000)}), (7, ${time(-500)}))`,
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
  "events.issue_pull_requests_public": `values('issue_key String, project String, repo String, number UInt64, opened_at Nullable(DateTime64(3)), merged_at Nullable(DateTime64(3)), closed_at Nullable(DateTime64(3))',
    ('DEMO-1','DEMO','example/example',1,${time(100)},${time(200)},NULL))`,
  "events.github_deliveries_public": `values('kind String, action String, repository String, number UInt64, received_at DateTime64(3), written_at DateTime64(3), payload String',
    ('pr','opened','example/example',1,${time(100)},${time(110)},'{}'),
    ('pr','closed','example/visible',2,${time(1_000_200)},${time(1_000_210)},'{}'),
    ('pr','opened','example/opened',3,${time(1_000_220)},${time(1_000_230)},'{}'))`,
  "events.issue_lives_public": `values('project String, issue_key String',
    ('DEMO','DEMO-1'), ('DEMO','DEMO-2'), ('DEMO','DEMO-3'), ('EXAMPLE','DEMO-4'))`,
  // The store has no `claim_periods` column until the store adds it.
  "system.columns": `values('database String, table String, name String',
    ('events','issue_sessions','found_by'), ('events','issue_sessions','version'))`,
};
tables["transcripts.tool_calls"] = tables["transcripts.calls"] ?? "";

// Restrict the SQL passed to the read-only store to local expressions over inline rows.
const localFunctions = new Set(
  `all and any argmax argmaxif argmaxornull arraydistinct arrayenumerate arrayexists arrayfilter
   arrayfirst arrayflatten arrayjoin arraymap arraymax arraymin arraypushback arraypushfront
   arrayzip as assumenotnull cast char cityhash64 coalesce concat count countif distinct empty
   extract extractall from fromunixtimestamp64milli greatest grouparray groupuniqarray has hex if
   ifnull in indexof intdiv isnotnull isnull join jsonextract jsonextractraw jsonextractstring
   least leftpad length lengthutf8 lower match max maxif maxornull maxornullif min minornull
   multiif not nullif on or over parsedatetime64besteffortornull position qualify row_number
   select sha256 splitbyregexp startswith substring substringutf8 sum todatetime64 toint64
   tojsonstring tonullable tostartofminute tostring touint64 touint64ornull touint8
   tounixtimestamp64milli tounixtimestamp64nano toyyyymm tuple tupleelement uniqexact upper using
   nullable prewhere where with`.split(/\s+/)
);

const namedSessionStatement =
  /^\/\* named session (author mask|Dispatch events|merge authority|merge changes|merge receipts|merge title issues|transcript changes) \*\/\n/;
const issueTreeStatement = /^\/\* issue tree authorized (keys|witnesses) \*\/\n/;
const joinUseNulls = " SETTINGS join_use_nulls = 1";

export function fixtureQuery(
  sql: string,
  params: BoundParameters,
  replaced: Record<string, string> = {}
): string {
  const namedStatement = namedSessionStatement.exec(sql);
  if (namedStatement) sql = sql.slice(namedStatement[0].length);
  const treeStatement = issueTreeStatement.exec(sql);
  if (treeStatement) sql = sql.slice(treeStatement[0].length);
  const needsJoinNulls = namedStatement?.[1] === "merge receipts" && sql.endsWith(joinUseNulls);
  if (needsJoinNulls) sql = sql.slice(0, -joinUseNulls.length).trimEnd();
  const resetFixture =
    [queries.recoverableWork, queries.recoverableWorkProofs, queries.intervalSizes].includes(sql) &&
    params.some(([name, value]) => name === "hosts" && value === recoveryHostsParam);
  const changeFixture = params.some(
    ([name, value]) =>
      name === "previous" &&
      Number(value) <= changeCut.previous &&
      Number(value) >= changeCut.previous - 7_200_000
  );
  const guardFixture = params.some(
    ([name, value]) => name === "observedAt" && value === String(guardCut.observedAt)
  );
  const parentsFixture = params.some(
    ([name, value]) =>
      name === "observedAt" &&
      (value === String(parentsPrevious) || value === String(parentsObservedAt))
  );
  const revisionFixture = params.some(
    ([name, value]) =>
      name === "previous" &&
      Number(value) <= revisionPrevious &&
      Number(value) >= revisionPrevious - 7_200_000
  );
  const skillFixture =
    sql === skillCallsQuery || sql === skillPriorCallsQuery || sql === skillHistoryCallsQuery;
  const namedChangeFixture =
    namedStatement?.[1] === "transcript changes" &&
    params.some(([name, value]) => name === "since" && value === String(namedReadCut.from));
  const namedTitleFixture =
    (namedStatement?.[1] === "merge receipts" || namedStatement?.[1] === "merge title issues") &&
    params.some(
      ([name, value]) => name === "projects" && value === fixtureParam(namedTitleProjects)
    );
  const relations: Record<string, string> = {
    ...tables,
    ...(resetFixture ? recoveryResetRelations : {}),
    ...(changeFixture ? changeRelations : {}),
    ...(revisionFixture ? revisionRelations : {}),
    ...(metadataObservations.includes(Number(params.find(([name]) => name === "observedAt")?.[1]))
      ? metadataRelations(Number(params.find(([name]) => name === "observedAt")?.[1]))
      : {}),
    ...(guardFixture ? guardRelations : {}),
    ...(namedChangeFixture ? namedChangeRelations : {}),
    ...(namedTitleFixture ? namedTitleRelations : {}),
    ...(treeStatement ? issueTreeRelations : {}),
    ...(parentsFixture ? parentsRelations : {}),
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
    /^(?:\s+AS\s+\w+|\s+[cp]\b)?\s*(?:$|\)|(?:WHERE|JOIN|LEFT|RIGHT|FULL|INNER|CROSS|ON|USING|PREWHERE|ORDER|GROUP|HAVING|ARRAY|QUALIFY|LIMIT|UNION)\b)/i;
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
  // The inline relations have no MergeTree marks. Keep the same predicates as logical filters.
  if (sql.includes(" PREWHERE ")) {
    sql = sql.replace(
      /\s+PREWHERE \((host, session_id(?:, version)?)\) IN /g,
      (_, key) => ` WHERE (${key}) IN `
    );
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
  const bound = sql.replace(/\{(\w+):([^}]+)\}/g, (_, key, type) => {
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
          : /^\[(?:'[a-zA-Z0-9_-]*'(?:,'[a-zA-Z0-9_-]*')*)?\]$/;
      assert(array.test(value), "Unexpected synthetic fixture array");
    } else {
      assert(
        /^(?:U?Int(?:8|32|64))$/.test(type) && /^-?\d+$/.test(value),
        "Unexpected synthetic fixture integer"
      );
    }
    return `CAST(${value}, '${type}')`;
  });
  return needsJoinNulls ? `${bound}${joinUseNulls}` : bound;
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

type IssueRow = {
  key: string;
  project: string;
  title: string | null;
  ancestors: string[];
  hasSnapshot: boolean;
  newestEvent: string;
  snapshotEvent: string;
};

/**
 * The issue read after a previous refresh takes the events that refresh did not read, and its
 * answer set against the earlier one, newer against older as the writer does, equals a whole read
 * at the new cut. The earlier refresh observed at `at + 30` with its window ending there; the
 * fixture's DEMO-1 then has a new artifact (written at 40 and again at 50), a comment issued past
 * the window's end and an update written at the observation, which neither read takes.
 */
export async function verifyIssueChanges(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const issues = async (cut: {
    to: number;
    observedAt: number;
    previous: number;
    previousTo: number;
  }) =>
    (
      await read(
        queries.issues,
        Object.entries({
          from: String(sqlCut.from),
          to: String(cut.to),
          observedAt: String(cut.observedAt),
          issueKeys: "[]",
          previous: String(cut.previous),
          previousTo: String(cut.previousTo),
        })
      )
    )
      .trim()
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as IssueRow);
  const earlier = await issues({ to: at + 30, observedAt: at + 30, previous: 0, previousTo: 0 });
  const changed = await issues({
    to: sqlCut.to,
    observedAt: sqlCut.observedAt,
    previous: at + 30,
    previousTo: at + 30,
  });
  const whole = await issues({
    to: sqlCut.to,
    observedAt: sqlCut.observedAt,
    previous: 0,
    previousTo: 0,
  });
  const order = (issuedAt: number, eventId: number, writtenAt: number) =>
    `${String(issuedAt).padStart(15, "0")}${String(eventId).padStart(20, "0")}${String(writtenAt).padStart(15, "0")}`;
  assert.deepEqual(
    changed.map(({ key, hasSnapshot, newestEvent }) => [key, hasSnapshot, newestEvent]),
    [["DEMO-1", false, order(at + 55, 5, at + 50)]]
  );
  const merged = new Map(earlier.map((row) => [row.key, row]));
  for (const row of changed) {
    const kept = merged.get(row.key);
    if (kept === undefined) {
      merged.set(row.key, row);
      continue;
    }
    const newer = row.newestEvent > kept.newestEvent ? row : kept;
    const snapshot = row.snapshotEvent > kept.snapshotEvent ? row : kept;
    merged.set(row.key, {
      ...snapshot,
      project: newer.project,
      newestEvent: newer.newestEvent,
      hasSnapshot: kept.hasSnapshot || row.hasSnapshot,
    });
  }
  assert.deepEqual([...merged.values()], whole);
  assert.deepEqual(
    whole.map(({ key, title, hasSnapshot }) => [key, title, hasSnapshot]),
    [
      ["DEMO-1", "Child", true],
      ["DEMO-2", null, false],
      ["DEMO-3", "Top level", true],
      ["DEMO-4", null, false],
    ]
  );
}

const parentsPrevious = at + 300_000_000;
const parentsObservedAt = parentsPrevious + 100_000;
const parentsAt = parentsPrevious - at;
const parentSnapshot = (
  key: string,
  id: number,
  type: string,
  issued: number,
  payload: unknown,
  written = issued
) =>
  `('${key}','DEMO',${id},'${type}','','user',${time(parentsAt + issued)},${time(parentsAt + written)},${json(payload)})`;
const chainOf = (first: number, count: number) =>
  Array.from({ length: count }, (_, index) => `DEMO-${first + index}`);
const parentsRelations = {
  "events.dispatch_events_public": `values('issue_key String, project String, event_id UInt64, type String, actor_id String, actor_kind String, issued_at DateTime64(3), written_at DateTime64(3), payload String',
    ${[
      parentSnapshot("DEMO-101", 101, "issue.created", -50, {
        parent: "DEMO-102",
        ancestors: ["DEMO-102", "DEMO-103"],
      }),
      parentSnapshot("DEMO-114", 111, "issue.created", -45, {
        parent: "DEMO-122",
        ancestors: ["DEMO-122"],
      }),
      parentSnapshot("DEMO-120", 112, "issue.created", -25, {
        parent: "DEMO-232",
        ancestors: ["DEMO-232", "DEMO-121"],
      }),
      parentSnapshot("DEMO-104", 102, "issue.created", -40, {
        parent: "DEMO-102",
        ancestors: ["DEMO-102", "DEMO-105"],
      }),
      parentSnapshot("DEMO-108", 103, "issue.created", -30, {
        parent: "DEMO-109",
        ancestors: ["DEMO-109", "DEMO-110", "DEMO-109", "DEMO-110"],
      }),
      parentSnapshot("DEMO-112", 104, "issue.created", -20, {
        parent: "DEMO-301",
        ancestors: chainOf(301, 31),
      }),
      parentSnapshot("DEMO-113", 105, "issue.created", -10, { parent: "DEMO-114" }),
      parentSnapshot("DEMO-115", 106, "issue.created", -5, { parent: null, ancestors: [] }),
      parentSnapshot("DEMO-116", 107, "comment.created", -3, { ancestors: ["DEMO-117"] }),
      parentSnapshot("DEMO-101", 108, "issue.updated", 10, {
        parent: "DEMO-106",
        ancestors: ["DEMO-106", "DEMO-102", "DEMO-107"],
      }),
      parentSnapshot("DEMO-111", 109, "issue.created", 20, {
        parent: "DEMO-201",
        ancestors: chainOf(201, 32),
      }),
      parentSnapshot(
        "DEMO-118",
        110,
        "issue.updated",
        30,
        { parent: "DEMO-119", ancestors: ["DEMO-119"] },
        200_000
      ),
    ].join(",\n    ")})`,
};

type IssueParentRow = {
  key: string;
  parent: string | null;
  parentKnown: boolean;
  event: string;
  owner: string;
  knownParent: string | null;
  knownEvent: string | null;
  knownOwner: string | null;
};

/**
 * Each issue a snapshot names takes its parent from the newest such snapshot: the next issue after
 * its first place on the chain, so a chain that repeats a loop gives each issue on it one parent.
 * The last issue of a chain of `dispatchAncestorCap` ancestors, and the parent named by a snapshot
 * with no ancestor list, have unknown parents; a chain one shorter runs to a top-level issue. A
 * comment's ancestors and an update written after the observation name nothing. Beside it, each
 * issue has the newest snapshot that says its parent, which can be older than a newer snapshot
 * that stops at the issue, and none when no snapshot read says it. The read after a previous
 * refresh, kept where newer as the writer does, equals a whole read at the new cut.
 */
export async function verifyIssueParents(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const parents = async (cut: { to: number; previous: number }) =>
    (
      await read(
        queries.issueParents,
        Object.entries({
          from: String(sqlCut.from),
          to: String(cut.to),
          observedAt: String(cut.to),
          issueKeys: "[]",
          previous: String(cut.previous),
          previousTo: String(cut.previous),
        })
      )
    )
      .trim()
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as IssueParentRow);
  const earlier = await parents({ to: parentsPrevious, previous: 0 });
  const changed = await parents({ to: parentsObservedAt, previous: parentsPrevious });
  const whole = await parents({ to: parentsObservedAt, previous: 0 });
  const order = (offset: number, eventId: number) => {
    const ms = String(at + parentsAt + offset).padStart(15, "0");
    return `${ms}${String(eventId).padStart(20, "0")}${ms}`;
  };
  const merged = new Map(earlier.map((row) => [row.key, row]));
  const newer = (
    row: { event: string | null; owner: string | null },
    kept: { event: string | null; owner: string | null }
  ) =>
    (row.event ?? "") > (kept.event ?? "") ||
    ((row.event ?? "") === (kept.event ?? "") && (row.owner ?? "") >= (kept.owner ?? ""));
  for (const row of changed) {
    const kept = merged.get(row.key);
    if (kept === undefined) {
      merged.set(row.key, row);
      continue;
    }
    const newest = newer(row, kept) ? row : kept;
    const known =
      row.knownOwner !== null &&
      (kept.knownOwner === null ||
        newer(
          { event: row.knownEvent, owner: row.knownOwner },
          { event: kept.knownEvent, owner: kept.knownOwner }
        ))
        ? row
        : kept;
    merged.set(row.key, {
      ...newest,
      knownParent: known.knownParent,
      knownEvent: known.knownEvent,
      knownOwner: known.knownOwner,
    });
  }
  assert.deepEqual(
    [...merged.values()].sort((left, right) => (left.key < right.key ? -1 : 1)),
    whole
  );
  assert.deepEqual(
    changed.map(({ key }) => key),
    ["DEMO-101", "DEMO-102", "DEMO-106", "DEMO-107", "DEMO-111", ...chainOf(201, 32)].sort()
  );
  assert.equal(whole.length, 18 + 32 + 31);
  const row = (
    key: string,
    parent: string | null,
    parentKnown: boolean,
    offset: number,
    id: number,
    owner: string,
    known: [string | null, number, number, string] | null = parentKnown
      ? [parent, offset, id, owner]
      : null
  ): IssueParentRow => ({
    key,
    parent,
    parentKnown,
    event: order(offset, id),
    owner,
    knownParent: known ? known[0] : null,
    knownEvent: known ? order(known[1], known[2]) : null,
    knownOwner: known ? known[3] : null,
  });
  const picked = [
    "DEMO-101",
    "DEMO-102",
    "DEMO-103",
    "DEMO-109",
    "DEMO-110",
    "DEMO-113",
    "DEMO-114",
    "DEMO-115",
    "DEMO-231",
    "DEMO-232",
    "DEMO-331",
  ];
  assert.deepEqual(
    whole.filter(({ key }) => picked.includes(key)),
    [
      row("DEMO-101", "DEMO-106", true, 10, 108, "DEMO-101"),
      row("DEMO-102", "DEMO-107", true, 10, 108, "DEMO-101"),
      row("DEMO-103", null, true, -50, 101, "DEMO-101"),
      row("DEMO-109", "DEMO-110", true, -30, 103, "DEMO-108"),
      row("DEMO-110", "DEMO-109", true, -30, 103, "DEMO-108"),
      row("DEMO-113", "DEMO-114", true, -10, 105, "DEMO-113"),
      row("DEMO-114", null, false, -10, 105, "DEMO-113", ["DEMO-122", -45, 111, "DEMO-114"]),
      row("DEMO-115", null, true, -5, 106, "DEMO-115"),
      row("DEMO-231", "DEMO-232", true, 20, 109, "DEMO-111"),
      row("DEMO-232", null, false, 20, 109, "DEMO-111", ["DEMO-121", -25, 112, "DEMO-120"]),
      row("DEMO-331", null, true, -20, 104, "DEMO-112"),
    ]
  );
  // The read after the previous refresh holds no snapshot that says DEMO-232's parent, only the
  // newer chain that stops at it. So its known fields are null, and the merge keeps the older one.
  assert.deepEqual(
    changed.find(({ key }) => key === "DEMO-232"),
    row("DEMO-232", null, false, 20, 109, "DEMO-111")
  );
  console.log(
    "issue parents control: the newest snapshot naming each issue and the newest that says its parent, a loop's first places, a chain cut at the ancestor cap, a parent with no ancestor list, and a delta read merged like the writer, from ClickHouse"
  );
}

/**
 * The visibility read names each kept project by its kept issue and every other project the lives
 * show by its least issue key; a kept project whose kept issue the lives do not show is left out,
 * and so is a kept project the lives do not show at all (the store hid it).
 */
export async function verifyVisibleProjects(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const visible = async (kept: readonly [string, string][]) =>
    (
      await read(
        queries.visibleProjects,
        Object.entries({
          keptProjects: `[${kept.map(([project]) => quote(project)).join(",")}]`,
          keptIssues: `[${kept.map(([, issue]) => quote(issue)).join(",")}]`,
        })
      )
    )
      .trim()
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as { project: string; issueKey: string });
  assert.deepEqual(await visible([]), [
    { project: "DEMO", issueKey: "DEMO-1" },
    { project: "EXAMPLE", issueKey: "DEMO-4" },
  ]);
  assert.deepEqual(
    await visible([
      ["DEMO", "DEMO-3"],
      ["GONE", "GONE-1"],
    ]),
    [
      { project: "DEMO", issueKey: "DEMO-3" },
      { project: "EXAMPLE", issueKey: "DEMO-4" },
    ]
  );
  assert.deepEqual(
    await visible([
      ["DEMO", "DEMO-7"],
      ["EXAMPLE", "DEMO-4"],
    ]),
    [{ project: "EXAMPLE", issueKey: "DEMO-4" }]
  );
}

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
  const sizeNdjson = await read(
    queries.intervalSizes,
    params.filter(([name]) => name !== "revisions")
  );
  const sizes = sizeNdjson
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line))
    .map(({ sessionId, intervals }) => [sessionId, Number(intervals)])
    .sort(([a], [b]) => String(a).localeCompare(String(b)));
  assert.deepEqual(
    sizes,
    recoverySessions.map((id) => [id, 1])
  );
}

async function withLoopbackSources<T>(
  read: ReadSql,
  use: (sources: Sources) => Promise<T>,
  options: Parameters<typeof createSources>[2] = {}
): Promise<T> {
  let failure: unknown;
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      try {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        form.delete("query");
        const params = Array.from(form, ([key, value]): [string, string] => [
          key.slice("param_".length),
          String(value),
        ]);
        return storeAnswer(await read(sql, params, request.signal));
      } catch (error) {
        if (!request.signal.aborted) failure ??= error;
        return new Response(null, { status: 422 });
      }
    },
  });
  try {
    return await use(
      createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href }, undefined, options)
    );
  } catch (error) {
    throw failure ?? error;
  } finally {
    await store.stop(true);
  }
}

const changePrevious = at + 100_000_000;
export const changeCut = {
  from: at,
  to: changePrevious + 900_000,
  observedAt: changePrevious + 900_000,
  previous: changePrevious,
  previousTo: changePrevious,
};
const changeHost = "fixture-change";
const oldHistory = changePrevious - 3_000_000 - at;
const lateVisible = changePrevious - 300_000 - at;
const sincePrevious = changePrevious + 60_000 - at;
const afterCut = changeCut.observedAt + 60_000 - at;
const version = (offset: number) => String((at + offset) * 1000);
const changeRelations = {
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3), _block_number UInt64',
    ('${changeHost}',1,${time(oldHistory)},1), ('${changeHost}',2,${time(lateVisible)},2),
    ('${changeHost}',3,${time(sincePrevious)},3), ('${changeHost}',4,${time(afterCut)},4),
    ('${changeHost}',6,${time(lateVisible)},6))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('${changeHost}',1,'unchanged'), ('${changeHost}',2,'late-visible-load'),
    ('${changeHost}',3,'loaded-since'), ('${changeHost}',4,'committed-after-cut'),
    ('${changeHost}',5,'loading'))`,
  "transcripts.load_starts": `values('host String, batch Int32, started_at DateTime64(3)',
    ('${changeHost}',5,${time(sincePrevious)}))`,
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${changeHost}',6,'reset-in-late-batch',NULL), ('${changeHost}',3,'usage-only','usage'))`,
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3), _block_number UInt64',
    ('${changeHost}','old-invalidation',${time(oldHistory)},1),
    ('${changeHost}','late-visible-invalidation',${time(lateVisible)},2),
    ('${changeHost}','invalidated-after-cut',${time(afterCut)},3))`,
  "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(3), ended_at Nullable(DateTime64(3)), found_by String, worker_role String, role String, is_deleted UInt8, version UInt64',
    ('DEMO-1','${changeHost}','old-link',${time(0)},${time(changePrevious + 600_000 - at)},'title','','',0,${version(oldHistory)}),
    ('DEMO-1','${changeHost}','late-visible-link',${time(0)},${time(1000)},'title','','',0,${version(lateVisible)}),
    ('DEMO-1','${changeHost}','moved-out-of-window',${time(-200_000)},${time(-100_000)},'title','','',0,${version(sincePrevious)}),
    ('DEMO-1','${changeHost}','deleted-link',${time(0)},${time(1000)},'title','','',0,${version(oldHistory)}),
    ('DEMO-1','${changeHost}','deleted-link',${time(0)},${time(1000)},'title','','',1,${version(sincePrevious)}),
    ('DEMO-007','${changeHost}','invalid-key-link',${time(0)},${time(1000)},'title','','',0,${version(sincePrevious)}),
    ('DEMO-1','','hostless-link',${time(0)},${time(1000)},'claim','','',0,${version(sincePrevious)}),
    ('DEMO-1','${changeHost}','linked-after-cut',${time(0)},${time(1000)},'title','','',0,${version(afterCut)}))`,
};

/**
 * The session-change read names every session whose rows a store write since the last refresh can
 * have moved: rows the replica showed late, and rows the store wrote after this refresh's cut but
 * before its reads, which the reads of the cut still see (a classifier answer is uncertified by a
 * batch or an invalidation after the cut). It names every link written since, in any state, so
 * the writer can read a changed session's links again; and it names no session for old history,
 * however far that history's link reaches into the window.
 */
export async function verifyChangeSelection(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const named = await withLoopbackSources(read, async (sources) => {
    assert(sources.changedSessions);
    return Array.fromAsync(
      sources.changedSessions(changeCut, AbortSignal.timeout(60_000)),
      ({ host, sessionId }) => [host, sessionId]
    );
  });
  assert.deepEqual(named, [
    ["", "hostless-link"],
    ...[
      "committed-after-cut",
      "deleted-link",
      "invalid-key-link",
      "invalidated-after-cut",
      "late-visible-invalidation",
      "late-visible-link",
      "late-visible-load",
      "linked-after-cut",
      "loaded-since",
      "loading",
      "moved-out-of-window",
      "reset-in-late-batch",
    ].map((session) => [changeHost, session]),
  ]);
}

const revisionPrevious = at + 200_000_000;
const revisionHost = "fixture-revision";
const beforeRevision = (minutes: number) => revisionPrevious - minutes * 60_000 - at;
const revisionRelations = {
  "events.session_intervals_epochs": `values('epoch UInt64, at DateTime64(3)',
    (1,${time(beforeRevision(17))}))`,
  "events.session_intervals_cuts": `values('taken_at DateTime64(3), cut_loads Int64, cut_inval Int64',
    (${time(beforeRevision(45))},10,1), (${time(beforeRevision(25))},30,1),
    (${time(beforeRevision(16))},30,2), (${time(beforeRevision(10))},40,2),
    (${time(beforeRevision(-1))},50,3))`,
  "events.session_state_sets": `values('host String, session_id String, version UInt64, cut_loads Int64, cut_inval Int64',
    ('${revisionHost}','run-3-ended-before',3,10,1), ('${revisionHost}','run-4-floor',4,30,1),
    ('${revisionHost}','run-5-shown-late',5,40,2), ('${revisionHost}','run-6-kept-newest',6,40,2),
    ('${revisionHost}','run-7',7,50,3), ('${revisionHost}','loaded-since',7,50,3))`,
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3), _block_number UInt64',
    ('${revisionHost}',1,${time(beforeRevision(35))},1),
    ('${revisionHost}',2,${time(beforeRevision(13))},2),
    ('${revisionHost}',3,${time(beforeRevision(-3))},3))`,
  "events.session_batches": `values('host String, batch Int32, session_id String',
    ('${revisionHost}',1,'loaded-long-before'), ('${revisionHost}',2,'loaded-in-overlap'),
    ('${revisionHost}',3,'loaded-since'), ('${revisionHost}',4,'loading'))`,
  "transcripts.load_starts": `values('host String, batch Int32, started_at DateTime64(3)',
    ('${revisionHost}',4,${time(beforeRevision(-2))}))`,
  "events.session_invalidations": `values('host String, session_id String, at DateTime64(3), _block_number UInt64',
    ('${revisionHost}','invalidated-long-before',${time(beforeRevision(35))},1),
    ('${revisionHost}','invalidated-since',${time(beforeRevision(-3))},2))`,
};

/**
 * The classifier change read, which runs just before the classifier revision read, names every
 * session whose answer a store write may have moved since the last refresh read the answers: a
 * batch loaded or invalidated from 15 minutes before that refresh's observation on (one the
 * replica showed late, or one written after it), a batch still loading, and a result of a run
 * that may have reached the replica after that read. Run 4's cut is older than the cut in effect
 * 15 minutes before the observation, so run 4 started before then and may have ended after it;
 * run 3 ended before run 4 started. The read names runs 4 to 7 with their run, and a session a
 * batch names as well with none, and leaves out older loads, invalidations and runs. It answers
 * null, so the writer reads every member, when the store wrote a classifier epoch since then, or
 * when no run at or before the newest kept one took an older cut.
 */
export async function verifyRevisionChanges(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const cut = {
    from: revisionPrevious - 86_400_000,
    to: revisionPrevious + 900_000,
    observedAt: revisionPrevious + 900_000,
    previous: revisionPrevious,
    previousTo: revisionPrevious,
  };
  const answers = await withLoopbackSources(read, async (sources) => {
    assert(sources.revisionChanges);
    const changes = sources.revisionChanges.bind(sources);
    const signal = AbortSignal.timeout(60_000);
    const named = async (readCut: ReadCut, since: string) =>
      (await changes(readCut, since, signal))?.map(({ host, sessionId, revision }) => [
        host,
        sessionId,
        revision ?? null,
      ]) ?? null;
    return {
      kept: await named(cut, "6"),
      epochSince: await named({ ...cut, previous: revisionPrevious - 180_000 }, "6"),
      noOlderRun: await named(cut, "2"),
    };
  });
  assert.deepEqual(answers, {
    kept: [
      ["invalidated-since", null],
      ["loaded-in-overlap", null],
      ["loaded-since", null],
      ["loading", null],
      ["run-4-floor", "4"],
      ["run-5-shown-late", "5"],
      ["run-6-kept-newest", "6"],
      ["run-7", "7"],
    ].map(([session, revision]) => [revisionHost, session, revision]),
    epochSince: null,
    noOlderRun: null,
  });
}

/**
 * A membership read of named sessions answers, for those sessions, what a read of every link
 * answers: the same rows and the same rejected links. It also gives each row its session's
 * transcript end, from batches loaded before the observation only. The fixture holds a link in the
 * window by its transcript only, whose older batch has another title and folder, a deleted link, a
 * link whose newest row moved its span, a link whose transcript load is after the cut, a link with
 * no host and one with an invalid issue key.
 */
export async function verifyNamedMembers(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  await withLoopbackSources(read, async (sources) => {
    const answer = async (cut: ReadCut) => {
      const rejected: RejectedLink[] = [];
      const rows = await Array.fromAsync(
        sources.memberships(cut, AbortSignal.timeout(60_000), (link) => rejected.push(link))
      );
      return { rows, rejected };
    };
    const cut = { ...sqlCut, previous: null };
    const whole = await answer(cut);
    const linked = [
      ...(tables["events.issue_sessions"] ?? "").matchAll(/\('[^']*','([^']*)','([^']*)'/g),
    ]
      .map(([, host = "", sessionId = ""]) => ({ host, sessionId }))
      .concat([{ host: h, sessionId: "not-linked" }]);
    const names = (rows: readonly SessionKey[]) => rows.map((row) => row.sessionId);
    assert(names(whole.rows).includes("stale-link"));
    assert(!names(whole.rows).includes("deleted"));
    assert(!names(whole.rows).includes("late-batch"));
    assert.deepEqual(
      whole.rows.find((row) => row.sessionId === s && row.host === h)?.startedAt,
      at + 8
    );
    assert.deepEqual(names(whole.rejected), ["malformed-link", hostlessSession]);
    const withoutEnds = ({
      rows,
      rejected,
    }: {
      rows: MembershipRecord[];
      rejected: RejectedLink[];
    }) => ({
      rows: rows.map(({ transcriptTo: _, ...row }) => row),
      rejected: rejected.map(({ transcriptTo: _, ...link }) => link),
    });
    const named = await answer({ ...cut, sessions: linked });
    assert.deepEqual(withoutEnds(named), whole);
    assert.deepEqual(
      named.rows
        .filter((row) => [s, "stale-link", "membership-only"].includes(row.sessionId))
        .map((row) => [row.host, row.sessionId, row.transcriptTo]),
      [
        [h, s, at + 990],
        [other, s, null],
        [h, "stale-link", at + 3000],
        [h, "membership-only", null],
      ]
    );
    const some = new Set(["stale-link", "deleted", "late-batch", s, hostlessSession]);
    const chosen = (rows: readonly SessionKey[]) => rows.filter((row) => some.has(row.sessionId));
    assert.deepEqual(withoutEnds(await answer({ ...cut, sessions: chosen(linked) })), {
      rows: chosen(whole.rows),
      rejected: chosen(whole.rejected),
    });
  });
}

const metadataCut = {
  from: at + 800_000,
  to: at + 850_000,
  observedAt: at + 860_000,
};
const metadataObservations = [
  metadataCut.observedAt,
  metadataCut.observedAt + 1,
  metadataCut.observedAt + 2,
];
const metadataHost = "fixture-meta";

function metadataRelations(observedAt: number) {
  const phase = metadataObservations.indexOf(observedAt);
  const rows = ["issue-link", "child", "visit"].flatMap((id) =>
    [100, 102, 105]
      .filter((batch) => batch === 105 || (phase !== 2 && batch === 100) || phase === 1)
      .map((batch) => {
        const after = batch === 105;
        return `('${metadataHost}','${id}',${batch},${time(801_000)},${time(845_000)},'${after ? "/legion/workspaces/example/repo/demo-1" : "/fixture/other"}','${after ? "Legion worker · DEMO-1" : "Committed title"}','${after ? "future-role" : "worker"}','root')`;
      })
  );
  return {
    "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3)',
      ('${metadataHost}',100,${time(820_000)}), ('${metadataHost}',102,${time(840_000)}), ('${metadataHost}',105,${time(870_000)}))`,
    "transcripts.sessions": `values('host String, session_id String, batch Int32, started_at DateTime64(3), ended_at DateTime64(3), cwd String, title String, role String, parent_session String', ${rows.join(",")})`,
    "events.session_batches": `values('host String, batch Int32, session_id String',
      ${["issue-link", "child", "visit"].flatMap((id) => [100, 102, 105].map((batch) => `('${metadataHost}',${batch},'${id}')`)).join(",")})`,
    "events.issue_sessions": `values('issue_key String, host String, session_id String, started_at DateTime64(9), ended_at DateTime64(9), found_by String, role String, worker_role String, version UInt64, is_deleted UInt8',
      ('DEMO-1','${metadataHost}','issue-link',${time(801_000)},${time(845_000)},'claim','worker','',1,0))`,
    "events.stage_visits_public": `values('issue_key String, started_at DateTime64(3), ended_at DateTime64(3), vid String, stage String, session String, sessions Array(String)',
      ('DEMO-1',${time(801_000)},${time(845_000)},'step/one','worker','visit',[]))`,
  };
}

function fixtureParam(value: Param, item = false): string {
  if (typeof value === "number") return String(value);
  if (typeof value === "string") return item ? quote(value) : value;
  return `[${value.map((entry) => fixtureParam(entry, true)).join(",")}]`;
}

function fixtureReader(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
): StoreReader {
  return async function* (sql, params, decode) {
    const bound = Object.entries(params).map(([key, value]) => [key, fixtureParam(value)] as const);
    for (const line of (await read(sql, bound)).split("\n"))
      if (line.trim()) yield decode(JSON.parse(line));
  };
}

export async function verifyIssueTreeAuthorizationSql(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const store = fixtureReader(read);
  const signal = AbortSignal.timeout(60_000);
  const earlier = { project: "ORCHID", key: "ORCHID-9" };
  const sameProjectAtCut = { project: "ORCHID", key: "ORCHID-1" };
  const otherProjectAtCut = { project: "MAPLE", key: "MAPLE-1" };
  const readRows = async (sql: string, params: Record<string, Param>) => {
    const rows = await Array.fromAsync(
      store(sql, params, (row) => row as { project: string; key: string }, signal)
    );
    return rows.sort((a, b) => a.key.localeCompare(b.key));
  };
  for (const [to, label, keys, witnesses] of [
    [
      issueTreeCut + 1,
      "after the filing time",
      [otherProjectAtCut, sameProjectAtCut, earlier],
      [otherProjectAtCut, sameProjectAtCut],
    ],
    [issueTreeCut, "at the filing time", [earlier], [earlier]],
  ] as const) {
    assert.deepEqual(
      await readRows(publicIssueTreeIssues, { keys: ["MAPLE-1", "ORCHID-1", "ORCHID-9"], to }),
      keys,
      `Issue-tree keys ${label}`
    );
    assert.deepEqual(
      await readRows(publicIssueTreeWitnesses, { projects: ["MAPLE", "ORCHID"], to }),
      witnesses,
      `Issue-tree witnesses ${label}`
    );
  }
}

export async function verifyNamedSessionReads(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const store = fixtureReader(read);
  const signal = AbortSignal.timeout(60_000);
  assert.deepEqual(await readNamedMergeAuthority(store, namedReadCut, ["DEMO"], signal), [
    { kind: "repo", repo: "example/visible" },
  ]);
  for (const [observedAt, expected] of [
    [namedReadCut.observedAt, [namedChangeSessions[0]]],
    [namedReadCut.observedAt + 2, namedChangeSessions],
  ] as const) {
    const changes = await changedNamedTranscripts(
      store,
      namedChangeSessions,
      namedReadCut.from,
      observedAt,
      signal
    );
    assert.deepEqual(changes.map(({ sessionId }) => sessionId).sort(), expected);
  }
}

export async function verifyNamedMergeTitleParser(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const receipts = await readNamedMergeReceipts(
    fixtureReader(read),
    namedTitleCut,
    namedTitleProjects,
    AbortSignal.timeout(60_000)
  );
  assert.deepEqual(
    receipts
      .sort((a, b) => a.number - b.number)
      .map(({ number, issueKeys, creditedIssueKeys }) => [
        number,
        [...issueKeys].sort(),
        creditedIssueKeys,
      ]),
    [
      [5, ["MAPLE-CORE-12", "ORCHID-9", "STONE-2"], ["STONE-2"]],
      [6, ["ORCHID-10"], []],
    ]
  );
}

/** Check committed link metadata, the session labels on both skills readers, and their refusals. */
export async function verifySessionMetadataAtCut(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const store = fixtureReader(read);
  const cut = {
    ...metadataCut,
    hosts: [metadataHost],
    sessions: ["issue-link"],
    issueKeys: ["DEMO-1"],
  };
  const signal = AbortSignal.timeout(60_000);
  for (const sql of [queries.members, queries.namedMembers]) {
    const [row] = await Array.fromAsync(
      store(sql, cut, (value) => value as MembershipRecord, signal)
    );
    assert.equal(row?.title, "Committed title");
    assert.deepEqual(row.evidence, ["claim"]);
    assert.equal(row.sessionRowState, "approximate");
  }
  const skillCut = { ...metadataCut, host: metadataHost };
  for (const [phase, observedAt] of metadataObservations.entries()) {
    const children = readSkillSubagents(
      store,
      { ...skillCut, issue: "", observedAt, session: "root", child: "child", limit: 1, offset: 0 },
      signal
    );
    const visits = readWorkflowSkillSessions(
      store,
      { ...skillCut, issue: "DEMO-1", observedAt, session: "" },
      5,
      signal
    );
    const [childPage, workflow] = await Promise.all([children, visits]);
    const certified = phase === 1;
    assert.equal(childPage.total, certified ? 1 : 0);
    assert.equal(childPage.replaced, !certified);
    assert.deepEqual(
      childPage.rows.map(({ sessionId, role }) => [sessionId, role]),
      certified ? [["child", "worker"]] : []
    );
    assert.equal(workflow.replaced, !certified);
    assert.deepEqual(
      workflow.rows.map(({ sessionId, role }) => [sessionId, role]),
      certified ? [["visit", "worker"]] : []
    );
  }
}

/**
 * The cut guard control's cut, which selects that control's rows by its observation alone. Host
 * `fixture-guard` committed batches 1 and 2 before the cut; its batch 3 loaded after it. No session
 * batch index names batch 3, as when the index has not caught up with a reset.
 */
export const guardCut = {
  from: at + 600_000,
  to: at + 770_000,
  observedAt: at + 777_000,
  previous: null,
};
const guardHost = "fixture-guard";
const guardCalls = `values('host String, session_id String, batch Int32, call_id String, started_at Nullable(DateTime64(3)), rev Int64',
    ('${guardHost}','call',1,'c1',${time(760_000)},1), ('${guardHost}','call',3,'c1',${time(760_000)},2),
    ('${guardHost}','first-row',3,'c2',${time(765_000)},1), ('${guardHost}','late-call',3,'c3',${time(780_000)},1),
    ('${guardHost}','no-start',3,'c4',NULL,1), ('${guardHost}','steady',1,'c5',${time(705_000)},1))`;
const guardRelations = {
  "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3), _block_number UInt64',
    ('${guardHost}',1,${time(700_000)},1), ('${guardHost}',2,${time(710_000)},2), ('${guardHost}',3,${time(800_000)},3),
    ('fixture-guard-restored',1,${time(700_000)},11), ('fixture-guard-restored',2,${time(710_000)},12),
    ('fixture-guard-open',1,${time(700_000)},4))`,
  "transcripts.load_starts": `values('host String, batch Int32, started_at DateTime64(3)',
    ('${guardHost}',3,${time(790_000)}), ('fixture-guard-open',2,${time(770_000)}))`,
  // `reset-then-usage`: a batch wrote a full reset, then a usage reset of the same file. FINAL on
  // the store would keep only the usage row; the guard reads every row, so it refuses the session.
  "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String)',
    ('${guardHost}',3,'reset',NULL), ('${guardHost}',3,'reset-empty',NULL), ('${guardHost}',3,'usage','usage'),
    ('${guardHost}',3,'reset-then-usage',NULL), ('${guardHost}',3,'reset-then-usage','usage'),
    ('${guardHost}',1,'committed-reset',NULL))`,
  "transcripts.tool_calls": guardCalls,
  "transcripts.calls": `(SELECT * FROM ${guardCalls} ORDER BY rev DESC LIMIT 1 BY host, session_id, call_id)`,
  "transcripts.sessions": `values('host String, session_id String, batch Int32',
    ('${guardHost}','steady',1), ('${guardHost}','session-row',3))`,
  "transcripts.messages": `values('host String, session_id String, batch Int32, ts Nullable(DateTime64(3)), role String, kind String',
    ('${guardHost}','steady',1,${time(705_000)},'assistant','assistant'),
    ('${guardHost}','call',1,${time(760_000)},'assistant','assistant'),
    ('fixture-guard-never','${s}',1,${time(705_000)},'assistant','assistant'))`,
};

/**
 * The cut guard's statements on ClickHouse, then the points read that uses them: a host with no
 * load before the cut refuses the whole read when a session of it is in the read, and only shows
 * unknown when it is only a link host; a same-count restore changes the host's generation; each
 * session a batch the cut did not commit can have changed is refused, and no other.
 */
export async function verifyCutGuard(
  read: (sql: string, params: BoundParameters) => string | Promise<string>
) {
  const rows = (ndjson: string) =>
    ndjson
      .trim()
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line));
  const observedAt = String(guardCut.observedAt);
  const hostNames = [
    "fixture-guard",
    "fixture-guard-never",
    "fixture-guard-open",
    "fixture-guard-restored",
  ];
  const hosts = (
    await rows(
      await read(cutHostsSql, [
        ["hosts", `[${hostNames.map(quote).join(",")}]`],
        ["observedAt", observedAt],
      ])
    )
  ).map(({ host, state, loads, batch, at: loaded, block, hash }) => ({
    host,
    state,
    generation: [loads, batch, loaded, block].map(String),
    hash: String(hash),
  }));
  const generation = ["2", "2", String(at + 710_000)];
  assert.deepEqual(
    hosts.map(({ host, state, generation }) => [host, state, generation]),
    [
      [guardHost, "committed", [...generation, "2"]],
      ["fixture-guard-open", "committed", ["1", "1", String(at + 700_000), "4"]],
      ["fixture-guard-open", "open", ["1", "2", String(at + 770_000), "0"]],
      ["fixture-guard-restored", "committed", [...generation, "12"]],
    ]
  );
  assert.notEqual(hosts[0]?.hash, hosts[3]?.hash);
  const keys = [
    "call",
    "committed-reset",
    "first-row",
    "late-call",
    "no-start",
    "reset",
    "reset-empty",
    "reset-then-usage",
    "session-row",
    "steady",
    "usage",
  ];
  const sessionParams: BoundParameters = [
    ["hosts", `[${keys.map(() => quote(guardHost)).join(",")}]`],
    ["observedAt", observedAt],
    ["sessions", `[${keys.map(quote).join(",")}]`],
  ];
  for (const [depends, expected] of [
    [
      {},
      [
        ["reset", "reset"],
        ["reset-empty", "reset"],
        ["reset-then-usage", "reset"],
      ],
    ],
    [
      { toolCalls: true },
      [
        ["call", "unproven_call"],
        ["first-row", "unproven_call"],
        ["no-start", "unproven_call"],
        ["reset", "reset"],
        ["reset-empty", "reset"],
        ["reset-then-usage", "reset"],
      ],
    ],
    [
      { sessionsLatest: true },
      [
        ["reset", "reset"],
        ["reset-empty", "reset"],
        ["reset-then-usage", "reset"],
        ["session-row", "newer_session_row"],
      ],
    ],
    [
      { toolCalls: true, sessionsLatest: true },
      [
        ["call", "unproven_call"],
        ["first-row", "unproven_call"],
        ["no-start", "unproven_call"],
        ["reset", "reset"],
        ["reset-empty", "reset"],
        ["reset-then-usage", "reset"],
        ["session-row", "newer_session_row"],
      ],
    ],
  ] as const) {
    const sessions = await read(cutSessionsSql(depends), sessionParams);
    assert.deepEqual(
      rows(sessions).map(({ sessionId, reason }) => [sessionId, reason]),
      expected,
      `refused sessions for ${JSON.stringify(depends)}`
    );
  }
  let clock = guardCut.observedAt + openLoadWait.cutAgeMs - 10_000;
  const waits: string[] = [];
  const wait: OpenLoadWait = {
    ...openLoadWait,
    now: () => clock,
    sleep: async (ms) => {
      clock += ms;
    },
    log: (line) => waits.push(line),
  };
  await withLoopbackSources(
    read,
    async (sources) => {
      const signal = AbortSignal.timeout(60_000);
      const points = async (sessions: SessionKey[]) => {
        const published: [string, number, number][] = [];
        try {
          for await (const { sessionId, at: point, count } of sources.activity(
            { ...guardCut, sessions },
            signal
          ))
            published.push([sessionId, point - at, count]);
          return { published };
        } catch (error) {
          return { published, error };
        }
      };
      const steady = { host: guardHost, sessionId: "steady" };
      const never = await points([steady, { host: "fixture-guard-never", sessionId: s }]);
      assert.deepEqual(never.published, []);
      assert(never.error instanceof HostCoverageError);
      assert.deepEqual(never.error.hosts, [{ host: "fixture-guard-never", status: "no_baseline" }]);
      assert.deepEqual(await points([steady]), { published: [["steady", 705_000, 2]] });
      const coverage = await sources.coverage(guardCut, signal, {
        invalidKey: 0,
        noHost: 0,
        unreadable: 0,
        hosts: [guardHost, "fixture-guard-link"],
      });
      const link = coverage.find(
        (row) => row.source === "transcripts" && row.host === "fixture-guard-link"
      );
      assert.deepEqual([link?.state, link?.detail], ["unknown", "No committed transcript load."]);
      const open = await points([{ host: "fixture-guard-open", sessionId: s }]);
      assert(open.error instanceof HostCoverageError);
      assert.deepEqual(open.error.hosts, [{ host: "fixture-guard-open", status: "open_load" }]);
      assert.equal(open.error.waitedMs, 10_000);
      assert.deepEqual(waits, [
        "Activity stopped waiting at the cut for the load of fixture-guard-open (batch 2) to commit after 10 s: the cut is 30 minutes old.",
      ]);
      const changed = await points([steady, { host: guardHost, sessionId: "call" }]);
      assert.deepEqual(changed.published, [
        ["call", 760_000, 1],
        ["steady", 705_000, 2],
      ]);
      assert(changed.error instanceof SessionCoverageError);
      assert.deepEqual(changed.error.keys, [{ host: guardHost, sessionId: "call" }]);
    },
    { openLoadWait: wait }
  );
  console.log(
    "cut guard control: no-baseline member and link hosts, an open load waited for until the cut's age bound, a same-count restore, and each session change after the cut, from ClickHouse"
  );
}

const nativeReadTimeoutMs = 25_000;

/**
 * The command that runs one synthetic read and prints its rows as JSONEachRow, with the SQL as its
 * last argument: `clickhouse local` when `ACTIVITY_CLICKHOUSE_LOCAL` names its binary, which runs
 * the inline rows on this machine, or else `tq sql`, which sends them to the store.
 */
function clickHouseCommand(): string[] {
  const local = process.env.ACTIVITY_CLICKHOUSE_LOCAL;
  if (local) return [local, "local", "--format", "JSONEachRow", "--query"];
  const tq = Bun.which("tq");
  assert(tq, "Install tq, or set ACTIVITY_CLICKHOUSE_LOCAL, to run the synthetic SQL controls");
  return [tq, "sql", "--format", "JSONEachRow"];
}

async function readClickHouseAttempt(command: readonly string[], sql: string, signal: AbortSignal) {
  signal.throwIfAborted();
  const child = Bun.spawn(
    [
      ...command,
      `${sql}${sql.endsWith(joinUseNulls) ? "," : " SETTINGS "}max_execution_time=10,max_memory_usage=1500000000`,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  let escalation: NodeJS.Timeout | undefined;
  const terminate = () => {
    if (escalation !== undefined || child.exitCode !== null || child.signalCode !== null) return;
    child.kill("SIGTERM");
    escalation = setTimeout(() => {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    }, 250);
  };
  let timedOut = false;
  const timeout = setTimeout(() => {
    timedOut = true;
    terminate();
  }, nativeReadTimeoutMs);
  signal.addEventListener("abort", terminate, { once: true });
  try {
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    assert(
      !timedOut,
      `Synthetic ClickHouse read timed out after ${nativeReadTimeoutMs} ms (${code}): ${stderr}`
    );
    return { stdout, stderr, code, signalCode: child.signalCode };
  } finally {
    clearTimeout(timeout);
    signal.removeEventListener("abort", terminate);
    terminate();
    await Promise.allSettled([child.exited]);
    clearTimeout(escalation);
  }
}

async function readClickHouse(command: readonly string[], sql: string, signal: AbortSignal) {
  for (let attempt = 1; ; attempt++) {
    const { stdout, stderr, code, signalCode } = await readClickHouseAttempt(command, sql, signal);
    signal.throwIfAborted();
    if (code === 0) return stdout;
    const transient = signalCode === "SIGTERM" || /ClickHouse 50[234]\b/.test(stderr);
    assert(
      transient && attempt < 3,
      `Synthetic ClickHouse read failed (${code ?? signalCode}): ${stderr}\n${sql.slice(0, 300)}`
    );
  }
}

class NativeReads {
  private readonly controller = new AbortController();
  private readonly pending = new Set<Promise<string>>();

  constructor(private readonly command: readonly string[]) {}

  read(sql: string, signal?: AbortSignal) {
    const read = readClickHouse(
      this.command,
      sql,
      signal ? AbortSignal.any([this.controller.signal, signal]) : this.controller.signal
    );
    this.pending.add(read);
    return read.finally(() => this.pending.delete(read));
  }

  async close() {
    this.controller.abort();
    await Promise.allSettled(this.pending);
  }

  async [Symbol.asyncDispose]() {
    await this.close();
  }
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
      ('${heldHost}','held','read','fixture.jsonl','read','{"path":"/fixture/skills/fixture/SKILL.md:raw"}',${time(10)},${time(11)},false,NULL,false,2,1,1),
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
      ('${h}','undated-offer','revised','fixture.jsonl','read','{"path":"/fixture/skills/earlier-version/SKILL.md:raw"}',${time(10)},${time(11)},false,NULL,false,1,1,1),
      ('${h}','undated-offer','revised','fixture.jsonl','read','{"path":"/fixture/skills/offered-guide/SKILL.md:raw"}',NULL,${time(12)},false,NULL,false,2,1,2),
      ('${h}','undated-offer','comparison','fixture.jsonl','read','{"path":"/fixture/skills/comparison-guide/SKILL.md:raw"}',${time(13)},${time(14)},false,NULL,false,3,1,1),
      ('${h}','dated-offer','comparison','fixture.jsonl','read','{"path":"/fixture/skills/comparison-guide/SKILL.md:raw"}',${time(13)},${time(14)},false,NULL,false,3,1,1),
      ('${h}','offer-edges','before','fixture.jsonl','ordinary','',${time(from - 1)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','offer-edges','from','fixture.jsonl','ordinary','',${time(from)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','offer-edges','inside','fixture.jsonl','ordinary','',${time(to - 1)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','offer-edges','to','fixture.jsonl','ordinary','',${time(to)},NULL,NULL,NULL,NULL,NULL,1,1),
      ('${h}','replaced-file','old','fixture.jsonl','ordinary','',${time(10)},NULL,NULL,NULL,NULL,NULL,1,1))`,
    "transcripts.messages": `(SELECT *, toInt64(lengthUTF8(text)) AS text_chars, toLowCardinality('line') AS text_source
     FROM values('host String, session_id String, batch Int32, ts Nullable(DateTime64(3)), kind String, text String, raw_file String, raw_line Int64, tool_call_id Nullable(String)',
      ('${heldHost}','held',1,${time(11)},'tool_result',${quote("# Fixture guide\nRead the retained instructions.")},'fixture.jsonl',2,'read'),
      ('${h}','undated-offer',1,${time(11)},'tool_result',${quote("# Earlier version\nRead the earlier instructions.")},'fixture.jsonl',1,'revised'),
      ('${h}','undated-offer',1,${time(12)},'tool_result',${quote("# Offered guide\nFollow the offered instructions.")},'fixture.jsonl',2,'revised'),
      ('${h}','undated-offer',1,${time(14)},'tool_result',${quote("# Comparison guide\nCompare the examples.")},'fixture.jsonl',3,'comparison'),
      ('${h}','dated-offer',1,${time(14)},'tool_result',${quote("# Comparison guide\nCompare the examples.")},'fixture.jsonl',3,'comparison')))`,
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

const sourceQueries = new Set<string>([
  ...Object.values(queries),
  ...cutGuardStatements,
  publicIssueTreeIssues,
  publicIssueTreeWitnesses,
  transcriptSubagentsQuery,
  workflowSkillSessionsQuery,
  ...[undefined, []].flatMap((sessions) =>
    [undefined, { host: legacyHost, root: legacyRoot }].map(
      (legacy) => experimentMembershipQuery({ ...sqlCut, previous: null, sessions }, legacy).sql
    )
  ),
]);

async function verifyStandaloneControls(command: readonly string[]) {
  await using reads = new NativeReads(command);
  await verifySkillTranscriptCoverage((query) => reads.read(query));
  const versions = await reads.read(
    fixtureQuery(
      `SELECT session_id, worker_role, is_deleted, found_by FROM events.issue_sessions
       WHERE (issue_key = 'DEMO-1' AND host = '${h}' AND session_id IN ('${s}', 'deleted'))
          OR (issue_key = 'DEMO-007' AND host = 'fixture-unverified')
          OR (issue_key = 'DEMO-1' AND host = '' AND session_id = '${hostlessSession}')
       ORDER BY session_id, version`,
      []
    )
  );
  const versionRows = versions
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
  const visits = await reads.read(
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
  );
  const visitMembers = visits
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
  const guideCommand = JSON.stringify({ path: "skill://garden-tools/sample" });
  const guideHeader = "/fixture/garden-tools/skills/sample/SKILL.md";
  const guideText = `[Skill file: ${guideHeader}]\n# Guide café`;
  const ambiguousBundleText =
    "Note: interpreted as 2 paths: notes.txt:raw, skill://maple-tools/zephyr\n\nNotes with an example header:\n\n[Skill file: /fixture/maple-tools/skills/zephyr/SKILL.md]\n\nPlain resource text";
  const missingResultIds = [
    "native-no-result",
    "native-wrong-host",
    "native-wrong-session",
    "native-wrong-file",
    "native-wrong-line",
  ];
  const truncatedNotices = [
    ["native-window", "[Showing lines 1-2 of 4. Use :3 to continue]"],
    ["native-column", "[Some lines truncated to 768 chars. Use :raw:2-2 to read line 2 whole]"],
    ["native-joined", "[17 results limit reached. Some lines truncated to 512 bytes]"],
    [
      "native-more",
      "[More lines in file (4KB total; not scanned to EOF). Use guide:3 to continue]",
    ],
    ["native-not-eof", "[File not scanned to EOF]"],
    [
      "native-line-budget",
      "[Line 2 is 8KB, exceeds 4KB limit. Hashline output requires full lines; cannot emit an editable numbered preview for a truncated line.]",
    ],
    ["native-elided-bytes", "[…400B elided…]"],
    ["native-elided-lines", "[…5ln elided…]"],
    ["native-summary", "[…4ln elided; re-read needed ranges with guide:3-6]"],
    ["native-artifact", "[raw output: artifact://42]"],
    ["native-artifact-error", "[Full output was not saved completely (artifact write failed)]"],
    [
      "native-shaken-region",
      "Before [shaken ~12 tokens — recover: artifact://51 (region 1)] after",
    ],
    ["native-shaken-short", "[shaken ~7 tokens]"],
    ["native-shaken-result", "[shaken tool result]"],
    ["native-pruned", "[pruned tool result]"],
    ["native-output-limit", "[Output truncated - 25 tokens]"],
    ["native-masked", "The captured value is [REDACTED:example]."],
    ["native-ellipsis", "  …"],
    ["native-numbered-ellipsis", "8: ... 3 lines"],
  ] as const;
  const localGuide = "/fixture/skills/sample/SKILL.md";
  const localRead = JSON.stringify({ path: localGuide });
  const placeholderOnly = [
    ["native-file-placeholder", localRead, "[shaken ~7 tokens]"],
    ["shell-placeholder", `cat ${localGuide}`, "[shaken ~7 tokens]"],
    ["native-superseded", localRead, "[Superseded by a newer read of this file]"],
    ["native-uneventful-elision", localRead, "[Uneventful result elided]"],
    ["native-stale-elision", localRead, "[Stale result elided - 13 tokens]"],
    ["native-fallback-truncation", localRead, "[Output truncated]"],
  ] as const;
  const standaloneReceipts = [
    [
      "native-empty-file-notice",
      guideCommand,
      `[Skill file: ${guideHeader}]\nLine 1 is beyond end of file (0 lines total). The file is empty.`,
    ],
    ["native-header-only", guideCommand, `[Skill file: ${guideHeader}]\r\n \t\r\n`],
    ["native-actual-guide", guideCommand, guideText],
    [
      "native-resource-guide",
      guideCommand,
      "[Skill file: /fixture/garden-tools/skills/sample/SKILL.md]\n# Guide café",
    ],
    ["native-error-text", guideCommand, "Error: ENOENT: no such file or directory"],
    ["native-empty-directory", localRead, "(empty directory)"],
    ["native-directory-listing", localRead, ".\n  - example.txt"],
    ["native-local-guide", localRead, "# Sample guide\nRead both examples."],
  ] as const;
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
    ["native-quoted-bundle", '{"path":"notes.txt:raw;skill://maple-tools/zephyr"}', 20, false, 15],
    ["native-genuine-bundle", '{"path":"notes.txt:raw;skill://maple-tools/zephyr"}', 20, false, 16],
    ["native-quoted-error", '{"path":"notes.txt:raw;skill://maple-tools/zephyr"}', 20, false, 17],
    ["native-quoted-local", '{"path":"notes.txt:raw;skills/atlas/SKILL.md"}', 20, false, 18],
    ...missingResultIds.map((id) => [id, guideCommand, 20, false, 20] as const),
    ["native-ambiguous-line", guideCommand, 20, false, null],
    ["native-whole", guideCommand, 20, false, 20],
    ["native-wrong-namespace", guideCommand, 20, false, 20],
    ["native-quoted", guideCommand, 20, false, 20],
    ["native-undated", guideCommand, 20, false, 20],
    ["native-blank", guideCommand, 20, false, 20],
    ["native-split", guideCommand, 20, false, 20],
    ["native-preview", guideCommand, 20, false, 20],
    ...standaloneReceipts.map(([id, command]) => [id, command, 20, false, 20] as const),
    ...truncatedNotices.map(([id]) => [id, guideCommand, 20, false, 20] as const),
    ...placeholderOnly.map(([id, command]) => [id, command, 20, false, 20] as const),
    ["shell-incomplete", "cat skills/incomplete/SKILL.md", 20, false, 20],
  ] as const;
  const callValues = `values(${quote(evidenceFields)},${evidenceCalls
    .map(
      ([id, command, end, background, line]) =>
        `('${h}','${s}','${id}','fixture.jsonl','${id.startsWith("native-") ? "read" : "exec_command"}',${quote(command)},${time(10)},${time(end)},false,0,${background},${line ?? "NULL"},1,1)`
    )
    .join(",")})`;
  const resultFields =
    "host String, session_id String, tool_call_id Nullable(String), raw_file String, raw_line Int64, ts Nullable(DateTime64(3)), kind String, text String, text_chars Int64, text_source LowCardinality(String), batch Int32";
  const resultRow = (
    call: string,
    line: number,
    text: string,
    {
      host = h,
      session = s,
      file = "fixture.jsonl",
      timestamp = time(20),
      textChars = Array.from(text).length,
      source = "line",
      batch = 1,
    } = {}
  ) =>
    `(${quote(host)},${quote(session)},${quote(call)},${quote(file)},${line},${timestamp},'tool_result',unhex('${Buffer.from(text).toString("hex")}'),${textChars},${quote(source)},${batch})`;
  const resultValues = `values(${quote(resultFields)},${[
    resultRow("launch", 1, "Backgrounded as job bg_1"),
    resultRow("completed", 2, "Backgrounded as job bg_2\n[raw output: artifact://42]"),
    resultRow(
      "missing",
      3,
      "cat: skills/missing/SKILL.md: No such file or directory\n[File not scanned to EOF]"
    ),
    resultRow("bundle", 4, "# First file\ncat: skills/b/SKILL.md: No such file or directory"),
    resultRow("uncaptured", 5, "# Wrong host", { host: other, batch: 2 }),
    resultRow("uncaptured", 5, "# Wrong file", { file: "other-file.jsonl" }),
    resultRow("uncaptured", 12, "# Wrong line"),
    resultRow("clean", 6, "# Skill\nExample: Error: ENOENT: no such file or directory"),
    resultRow("unknown-line", 7, "Error: ENOENT: no such file or directory"),
    resultRow(
      "native-list",
      8,
      "Note: interpreted as 3 paths: skill://a, skill://b, skill://c\n\n[Skill file: /skills/a/SKILL.md]\n# First guide\n\n[Could not read skill://b: No such file or directory]"
    ),
    resultRow(
      "native-reference",
      9,
      "Note: interpreted as 2 paths: skill://other/references/review/SKILL.md, skill://review\n\n[Skill file: /skills/other/references/review/SKILL.md]\n[remaining result truncated]"
    ),
    resultRow(
      "native-spaced-path",
      10,
      "Note: interpreted as 2 paths: repo with spaces/skills/a/SKILL.md, skills/b/SKILL.md\n\n[spaces/skills/a/SKILL.md#ABCD]\nWrong file\n\n[skills/b/SKILL.md#BCDE]\nSecond"
    ),
    resultRow(
      "native-encoded-reference",
      11,
      "Note: interpreted as 2 paths: skill://other/%72eferences/review/SKILL.md, skill://review\n\n[Skill file: /skills/other/references/review/SKILL.md]\n[remaining result truncated]"
    ),
    resultRow(
      "native-encoded-and-main",
      12,
      "Note: interpreted as 2 paths: skill://other/references%2F./review/%53KILL.md, skill://review\n\n[Skill file: /skills/other/references/review/SKILL.md]\nReference\n\n[Skill file: /skills/review/SKILL.md]\nGuide"
    ),
    resultRow(
      "native-link-only",
      13,
      "Note: interpreted as 2 paths: skill://other/links/document, skill://review\n\n[Skill file: /plugins/pkg/other/references/review/SKILL.md]\nReference"
    ),
    resultRow(
      "native-link-and-main",
      14,
      "Note: interpreted as 2 paths: skill://other/links/document, skill://review\n\n[Skill file: /plugins/pkg/other/references/review/SKILL.md]\nReference\n\n[Skill file: /plugins/pkg/other/references/review/SKILL.md]\nGuide"
    ),
    resultRow("native-quoted-bundle", 15, ambiguousBundleText),
    resultRow("native-genuine-bundle", 16, ambiguousBundleText),
    resultRow(
      "native-quoted-error",
      17,
      "Note: interpreted as 2 paths: notes.txt:raw, skill://maple-tools/zephyr\n\nExample:\n[Could not read skill://maple-tools/zephyr: No such file or directory]\n\nPlain resource text"
    ),
    resultRow(
      "native-quoted-local",
      18,
      "Note: interpreted as 2 paths: notes.txt:raw, skills/atlas/SKILL.md\n\nExample:\n[skills/atlas/SKILL.md#ABCD]\n\nGuide text"
    ),
    resultRow("native-wrong-host", 20, guideText, { host: other }),
    resultRow("native-wrong-session", 20, guideText, { session: "other" }),
    resultRow("native-wrong-file", 20, guideText, { file: "other-file.jsonl" }),
    resultRow("native-wrong-line", 19, guideText),
    resultRow("native-ambiguous-line", 19, guideText),
    resultRow("native-ambiguous-line", 20, guideText),
    resultRow(
      "native-whole",
      20,
      `${guideText}\nShowing an example\nThe notice says [Some lines truncated to 512 bytes].\nAn ellipsis … and an em dash — can appear in prose.`
    ),
    resultRow("native-whole", 19, "# An unrelated result line"),
    resultRow("native-wrong-namespace", 20, guideText.replace("garden-tools", "tool-shed")),
    resultRow("native-quoted", 20, `A guide header can look like this:\n${guideText}`),
    resultRow("native-undated", 20, guideText, { timestamp: "NULL" }),
    resultRow("native-blank", 20, " \n\t"),
    resultRow("native-split", 20, guideText, { textChars: Array.from(guideText).length + 4 }),
    resultRow("native-split", 20, "\nEnd", { textChars: Array.from(guideText).length + 4 }),
    resultRow("native-preview", 20, guideText, { source: "preview" }),
    ...standaloneReceipts.map(([id, , text]) => resultRow(id, 20, text)),
    ...truncatedNotices.map(([id, notice]) => resultRow(id, 20, `${guideText}\n\n${notice}`)),
    ...placeholderOnly.map(([id, , notice]) => resultRow(id, 20, notice)),
    resultRow(
      "shell-incomplete",
      20,
      "# Guide\nOutput incomplete: the command finished before its timeout, but delivery of its output stalled after the timeout and the rest was dropped"
    ),
  ].join(",")})`;
  const evidenceSelection = { ...sqlCut, host: h, session: s, issue: "DEMO-1" };
  const readSkillControlRows = async (
    query: string,
    params: BoundParameters,
    relations: Record<string, string>
  ) => {
    const rows: {
      sessionId: string;
      transcript: string | null;
      candidates: [string, ...unknown[]][];
      payload: string | null;
      appended: number;
    }[] = (await reads.read(fixtureQuery(query, params, relations)))
      .trim()
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line));
    assert.deepEqual(
      rows
        .filter(({ transcript }) => transcript !== null)
        .map(({ sessionId, transcript }) => [sessionId, transcript]),
      [[s, "present"]]
    );
    const callRows = rows.filter(({ candidates }) => candidates.length > 0);
    assert.equal(callRows.length, 1);
    const [callRow] = callRows;
    assert(callRow);
    return { rows, callRow };
  };
  const { rows: evidenceRows, callRow: evidenceRow } = await readSkillControlRows(
    skillCallsQuery,
    Object.entries(evidenceSelection).map(([key, value]) => [key, String(value)]),
    {
      "transcripts.calls": callValues,
      "transcripts.tool_calls": callValues,
      "transcripts.messages": resultValues,
      "transcripts.resets":
        "values('host String, batch Int32, session_id String, scope Nullable(String), raw_file String', ('unselected',1,'other',NULL,'other.jsonl'))",
      "transcripts.system_prompts":
        "values('host String, session_id String, raw_file String, entry_id String, ts Nullable(DateTime64(3)), kind String, block_index Int32, payload String, batch Int32', ('unselected','other','other.jsonl','prompt',NULL,'none',0,'',1))",
    }
  );
  assert.equal(evidenceRows.length, 2);
  assert.equal(evidenceRow.payload, null);
  const readEvidence: StoreReader = async function* (_query, _params, decode) {
    for (const row of evidenceRows) yield decode(row);
  };
  const {
    sessions: [evidence],
  } = await readSessionSkills(
    readEvidence,
    evidenceSelection,
    new AbortController().signal,
    "window"
  );
  assert.deepEqual(
    standaloneReceipts.map(([id]) => {
      const reads = evidence.reads.filter((read) => read.id === `${id}:0`);
      return [
        id,
        reads.map(({ state, reason }) => [state, reason]),
        unmatchedSkillOffers(["unrelated-example"], reads).map(({ state }) => state),
      ];
    }),
    [
      ["native-empty-file-notice", [["unknown", "result-missing"]], ["unknown"]],
      ["native-header-only", [["unknown", "result-missing"]], ["unknown"]],
      ["native-actual-guide", [["unknown", "reader-not-supported"]], ["unknown"]],
      ["native-resource-guide", [["unknown", "reader-not-supported"]], ["unknown"]],
      ["native-error-text", [["unknown", "reader-not-supported"]], ["unknown"]],
      ["native-empty-directory", [["unknown", "reader-not-supported"]], ["unknown"]],
      ["native-directory-listing", [["unknown", "reader-not-supported"]], ["unknown"]],
      ["native-local-guide", [["loaded", null]], ["not_observed"]],
    ]
  );
  const evidenceStates = Object.fromEntries(
    evidenceRow.candidates.map(([id]) => [
      id,
      evidence.reads.filter((read) => read.id.startsWith(`${id}:`)).map(({ state }) => state),
    ])
  );
  assert.deepEqual(evidenceStates, {
    launch: ["unknown"],
    completed: ["unknown"],
    missing: ["failed"],
    bundle: ["unknown", "unknown"],
    uncaptured: ["unknown", "unknown"],
    clean: ["loaded"],
    "unknown-line": ["failed"],
    "native-list": ["unknown", "unknown", "unknown"],
    "native-reference": ["unknown"],
    "native-spaced-path": ["unknown", "unknown"],
    "native-encoded-reference": ["unknown"],
    "native-encoded-and-main": ["unknown"],
    "native-link-only": ["unknown"],
    "native-link-and-main": ["unknown"],
    "native-quoted-bundle": ["unknown"],
    "native-genuine-bundle": ["unknown"],
    "native-quoted-error": ["unknown"],
    "native-quoted-local": ["unknown"],
    ...Object.fromEntries(missingResultIds.map((id) => [id, ["unknown"]])),
    "native-ambiguous-line": ["unknown"],
    "native-whole": ["unknown"],
    "native-wrong-namespace": ["unknown"],
    "native-quoted": ["unknown"],
    "native-undated": ["unknown"],
    "native-blank": ["unknown"],
    "native-split": ["unknown"],
    "native-preview": ["unknown"],
    "native-empty-file-notice": ["unknown"],
    "native-header-only": ["unknown"],
    "native-actual-guide": ["unknown"],
    "native-resource-guide": ["unknown"],
    "native-error-text": ["unknown"],
    "native-empty-directory": ["unknown"],
    "native-directory-listing": ["unknown"],
    "native-local-guide": ["loaded"],
    ...Object.fromEntries(truncatedNotices.map(([id]) => [id, ["unknown"]])),
    ...Object.fromEntries(placeholderOnly.map(([id]) => [id, ["unknown"]])),
    "shell-incomplete": ["unknown"],
  });
  const projected = new Map(evidenceRow.candidates.map((candidate) => [candidate[0], candidate]));
  const reasons = new Map(evidence.reads.map(({ id, reason }) => [id, reason]));
  for (const id of [
    "native-quoted-bundle",
    "native-genuine-bundle",
    "native-quoted-error",
    "native-quoted-local",
    "native-list",
    "native-spaced-path",
    "native-encoded-and-main",
    "native-link-and-main",
  ]) {
    const candidate = projected.get(id);
    const reads = evidence.reads.filter((read) => read.id.startsWith(`${id}:`));
    assert(candidate && reads.length > 0, id);
    assert.equal(candidate.length, 11, id);
    assert.match(String(candidate[10]), /^[A-F0-9]{64}$/, id);
    for (const read of reads) assert.equal(read.reason, "bundle-result-unattributed", read.id);
  }
  assert.deepEqual(
    projected.get("native-quoted-bundle")?.slice(1),
    projected.get("native-genuine-bundle")?.slice(1)
  );
  assert.deepEqual(
    projected.get("native-actual-guide")?.slice(1),
    projected.get("native-resource-guide")?.slice(1)
  );
  for (const id of [...missingResultIds, "native-ambiguous-line"]) {
    assert.deepEqual(projected.get(id)?.slice(8), [null, null, ""], id);
    assert.equal(reasons.get(`${id}:0`), "result-missing", id);
  }
  assert.equal(Number(projected.get("native-whole")?.[8]), at + 20);
  assert.deepEqual(projected.get("native-whole")?.slice(9), ["output", ""]);
  assert.equal(projected.get("native-quoted")?.[9], "output");
  assert.equal(projected.get("native-wrong-namespace")?.[9], "output");
  assert.equal(reasons.get("native-quoted:0"), "reader-not-supported");
  assert.equal(reasons.get("native-wrong-namespace:0"), "reader-not-supported");
  assert.deepEqual(projected.get("native-undated")?.slice(8), [null, "output", ""]);
  assert.equal(reasons.get("native-undated:0"), "result-missing");
  assert.equal(Number(projected.get("native-blank")?.[8]), at + 20);
  assert.equal(projected.get("native-blank")?.[9], null);
  assert.equal(reasons.get("native-blank:0"), "result-missing");
  for (const id of [
    "native-split",
    "native-preview",
    "shell-incomplete",
    ...truncatedNotices.map(([noticeId]) => noticeId),
    ...placeholderOnly.map(([id]) => id),
  ]) {
    assert.equal(Number(projected.get(id)?.[8]), at + 20, id);
    assert.equal(projected.get(id)?.[9], "truncated", id);
    assert.equal(reasons.get(`${id}:0`), "partial-read", id);
  }
  assert.equal(projected.get("missing")?.[9], "file-error");
  assert.equal(projected.get("completed")?.[9], "launch");
  assert.equal(reasons.get("completed:0"), "shell-output-unverified");
  assert(!JSON.stringify(evidenceRows).includes("No such file or directory"));
  console.log(
    "skill result control: exact receipt keys, native reader notices, unattributed results, truncated output"
  );

  const historicalCallRows = `
    ('${h}','${s}','before','retained.jsonl','read','{"path":"/fixture/skills/retained/SKILL.md:raw"}',${time(-10)},${time(-9)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','unresolved','retained.jsonl','read','{"path":"skill://garden-tools/seeds"}',${time(-8)},${time(-7)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','upper-receipt','retained.jsonl','read','{"path":"skill://upper"}',${time(-6)},${time(-5)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','reset','replaced.jsonl','read','{"path":"skill://reset"}',${time(-10)},${time(-9)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','left-boundary','retained.jsonl','read','{"path":"/fixture/skills/left/SKILL.md:raw"}',${time(0)},${time(1)},false,NULL,false,NULL,1,1),
    ('${h}','${s}','right-boundary','retained.jsonl','read','{"path":"skill://right"}',${time(120_000)},${time(120_001)},false,NULL,false,NULL,1,1)`;
  const lateHistoricalCall = `('${h}','${s}','late','retained.jsonl','read','{"path":"skill://late"}',${time(-10)},${time(-9)},false,NULL,false,NULL,3,1)`;
  const historicalOffer = JSON.stringify("<skills>\n- garden-tools/seeds: Seeds.\n</skills>");
  const excludedOffer = json("<skills>\n- garden-tools/roses: Roses.\n</skills>");
  const historicalRelations = {
    "transcripts.messages": `values(${quote(resultFields)},
      ${resultRow("before", 1, "# Retained", {
        file: "retained.jsonl",
        timestamp: time(-9),
      })},
      ${resultRow("upper-receipt", 2, "[Skill file: /skills/upper/SKILL.md]\n# After the cut", {
        file: "retained.jsonl",
        timestamp: time(120_000),
      })},
      ${resultRow("left-boundary", 3, "# In the window", {
        file: "retained.jsonl",
        timestamp: time(1),
      })})`,
    "transcripts.resets": `values('host String, batch Int32, session_id String, scope Nullable(String), raw_file String', ('${h}',2,'${s}',NULL,'replaced.jsonl'))`,
    "transcripts.system_prompts": `values('host String, session_id String, raw_file String, entry_id String, ts Nullable(DateTime64(3)), kind String, block_index Int32, payload String, batch Int32',
      ('${h}','${s}','retained.jsonl','catalog',${time(20)},'system-prompt',0,${quote(historicalOffer)},2),
      ('${h}','${s}','retained.jsonl','right-edge',${time(120_000)},'system-prompt',0,${excludedOffer},1),
      ('${other}','${s}','retained.jsonl','other-host',${time(20)},'system-prompt',0,${excludedOffer},1),
      ('${h}','other','retained.jsonl','other-session',${time(20)},'system-prompt',0,${excludedOffer},1),
      ('${h}','${s}','replaced.jsonl','reset-file',${time(20)},'system-prompt',0,${excludedOffer},1),
      ('${h}','${s}','retained.jsonl','catalog',${time(20)},'system-prompt',0,${excludedOffer},3))`,
    "transcripts.loads": `values('host String, batch Int32, loaded_at DateTime64(3)', ('${h}',1,${time(1)}),('${h}',2,${time(2)}),('${h}',3,${time(10_000_000)}))`,
  };
  const historicalSelection = {
    host: h,
    session: s,
    issue: "DEMO-1",
    from: at,
    to: at + 120_000,
    observedAt: sqlCut.observedAt,
  };
  const readHistoryPeriod = async (
    period: "before" | "window" | "all",
    candidates: string[],
    appended: number,
    includeLate = true
  ) => {
    const calls = `values(${quote(evidenceFields)},${historicalCallRows}${includeLate ? `,${lateHistoricalCall}` : ""})`;
    const payloads: string[] = [];
    const read: StoreReader = async function* (query, params, decode) {
      const { rows, callRow } = await readSkillControlRows(
        query,
        Object.entries(params).map(([key, value]) => [key, String(value)]),
        { ...historicalRelations, "transcripts.calls": calls, "transcripts.tool_calls": calls }
      );
      assert.equal(rows.length, period === "before" ? 2 : 3);
      assert.deepEqual(callRow.candidates.map(([id]) => id).sort(), candidates);
      assert.equal(callRow.appended, appended);
      for (const row of rows) {
        if (row.payload !== null) payloads.push(row.payload);
        yield decode(row);
      }
    };
    const {
      sessions: [session],
      transcriptIssue,
    } = await readSessionSkills(read, historicalSelection, new AbortController().signal, period);
    return { session, payloads, transcriptIssue };
  };
  const before = await readHistoryPeriod("before", ["before", "unresolved", "upper-receipt"], 1);
  assert.deepEqual(before.payloads, [], "before returns zero prompt rows");
  assert.deepEqual(
    before.session.reads.map(({ id, name, state, reason }) => [id, name, state, reason]),
    [
      ["before:0", "retained", "loaded", null],
      ["unresolved:0", "garden-tools/seeds", "unknown", "result-missing"],
      ["upper-receipt:0", "upper", "unknown", "completion-missing"],
    ]
  );
  assert.equal(before.session.offered, null);
  assert.equal(before.session.earlierReads, null);
  assert.equal(before.session.appended, true);
  assert.equal(before.session.callsObserved, null);
  assert.equal(before.transcriptIssue?.source, "skill transcript loading");

  const window = await readHistoryPeriod("window", ["left-boundary"], 0);
  assert.deepEqual(
    window.session.reads.map(({ id, state }) => [id, state]),
    [["left-boundary:0", "loaded"]]
  );
  assert.deepEqual(window.session.offered, ["garden-tools/seeds"]);
  assert.equal(window.session.appended, undefined);
  assert.equal(window.session.callsObserved, null);
  assert.equal(window.transcriptIssue?.source, "skill transcript replaced");
  assert.deepEqual(window.payloads, [historicalOffer]);

  const all = await readHistoryPeriod(
    "all",
    ["before", "left-boundary", "unresolved", "upper-receipt"],
    1
  );
  assert.deepEqual(all.session.earlierReads, before.session.reads);
  assert.deepEqual(all.session.reads, window.session.reads);
  assert.equal(all.session.offered, null);
  assert.equal(all.session.appended, true);
  assert.equal(all.session.callsObserved, null);
  assert.equal(all.transcriptIssue?.source, "skill transcript loading");
  assert.deepEqual(all.payloads, [historicalOffer]);

  const proved = await readHistoryPeriod(
    "all",
    ["before", "left-boundary", "unresolved", "upper-receipt"],
    0,
    false
  );
  assert.deepEqual(proved.session.earlierReads, before.session.reads);
  assert.deepEqual(proved.session.reads, window.session.reads);
  assert.deepEqual(proved.session.offered, window.session.offered);
  assert.equal(proved.session.callsObserved, 1);
  assert.equal(proved.transcriptIssue, undefined);
  assert.deepEqual(proved.payloads, [historicalOffer]);
  console.log(
    "skill history control: retained earlier reads, scoped catalog, committed reset, late batch and both window boundaries"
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
      assert(sourceQueries.has(sql), "The claim control accepts only emitted Activity source SQL");
      form.delete("query");
      const params = Array.from(form, ([key, value]): [string, string] => [
        key.slice("param_".length),
        String(value),
      ]);
      return storeAnswer(
        await reads.read(fixtureQuery(sql, params, claimRelations), request.signal)
      );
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
  } catch (error) {
    await reads.close();
    throw error;
  } finally {
    await claimStore.stop(true);
  }
  console.log(
    "claim-period control: a root claim row's two claims, one still open, an unnamed kind, and a row with claims and no kind, from ClickHouse"
  );
}

async function runNativeSqlWorkload(command: readonly string[]) {
  await using reads = new NativeReads(command);
  const recording = recordSql((sql, params, signal) => {
    assert(
      sourceQueries.has(sql) || namedSessionStatement.test(sql),
      "The synthetic recorder accepts only emitted Activity source SQL"
    );
    return reads.read(fixtureQuery(sql, params), signal);
  });
  const counts = await runSqlWorkload(recording.read, nativeReadTimeoutMs + 5_000);
  await verifyIssueTreeAuthorizationSql(recording.read);
  await verifyNamedSessionReads(recording.read);
  await verifyNamedMergeTitleParser(recording.read);
  await verifyRecoveryResets(recording.read);
  await verifyIssueChanges(recording.read);
  await verifyIssueParents(recording.read);
  await verifyVisibleProjects(recording.read);
  await verifyChangeSelection(recording.read);
  await verifyRevisionChanges(recording.read);
  await verifyNamedMembers(recording.read);
  await verifySessionMetadataAtCut(recording.read);
  await verifyCutGuard(recording.read);
  return { counts, rows: recording.recordings() };
}

if (import.meta.main) {
  const command = clickHouseCommand();
  const { counts, rows } = await runNativeSqlWorkload(command);
  await verifyStandaloneControls(command);
  const { modernOnly, configured, afterCut } = counts;
  console.log(
    `Experiment members: ${modernOnly} published without legacy config, ${configured} published with it, ${afterCut} read after the observation cut`
  );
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
