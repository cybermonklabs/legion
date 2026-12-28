package store

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const obsoleteHoldsPrecheckSQL = "obsolete_holds_precheck.sql"

var obsoleteHoldsStops = regexp.MustCompile(`raise exception '([^':]+):`)

var obsoleteHoldsStopIssue = regexp.MustCompile(`issue (LEGION-[0-9]+)`)

const obsoleteHoldsStopsFixture = `
insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,held_from,repo,github_repo,default_branch)
select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'held ' || n, 'held', 1, 'in_progress', 'A' || n, 1,
  case when n = 905 then 'retro' when n in (907, 909) then 'merging' when n in (901, 921) then 'implementing'
    when n = 924 then 'admitted' else 'testing' end,
  'acme/widgets', 'acme/widgets', 'main'
from unnest(array[901,902,903,904,905,906,907,908,909,910,911,912,913,914,921,922,923,924]) n;
insert into issue_holds (issue, held_at) select key, '2026-12-20T09:00:00Z' from issues;
insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
select key, 1, 1, 'owner', 'plan-' || lower(key), 'legion-legion-' || lower(key) || '-architect', '2026-12-19T06:00:00Z'
from issues where key not in ('LEGION-901', 'LEGION-924');
insert into plan_tasks (issue,generation,task,plan_version,block_text,state,hold_reason,running_kind,position,branch,step_wait,step_wait_since,join_reported)
select p.issue, 1, 'a', 1, 'Make the change.', 'held', '',
  case when p.issue = 'LEGION-905' then 'retro' when p.issue in ('LEGION-907', 'LEGION-909') then 'merge' else 'step' end,
  case when p.issue in ('LEGION-905', 'LEGION-907', 'LEGION-909') then 0 when p.issue = 'LEGION-902' then 5 else 2 end,
  'legion/' || p.issue,
  case when p.issue = 'LEGION-909' then 'agent' else '' end,
  case when p.issue = 'LEGION-909' then timestamptz '2026-12-20T09:00:00Z' end,
  case when p.issue = 'LEGION-922' then '{3}'::integer[] else '{}'::integer[] end
from issue_plans p;
insert into plan_steps (issue,generation,task,position,role,type,agent,together)
select t.issue, 1, 'a', s.position, s.role, s.type, s.role, s.position = 3 and t.issue in ('LEGION-904', 'LEGION-922')
from plan_tasks t cross join (values (1,'implementer','implementation'), (2,'tester','testing'), (3,'reviewer','review')) s (position, role, type);
insert into run_retros (issue,generation,tree,started_at,retro_beside_merge)
values ('LEGION-905',1,'LEGION-905','2026-12-19T06:00:00Z',true);
insert into step_starts (issue,task,kind,place,starts,claim,run,generation,entry,branch,role,entry_task,started_at,pr_repo,pr_number)
values
  ('LEGION-903','a','step',2,1,'legion-legion-legion-903-implementer','open',1,3,'legion/LEGION-903','implementer','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-904','a','step',3,1,'legion-legion-legion-904-reviewer','open',1,5,'legion/LEGION-904','reviewer','Review it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-906','a','step',2,1,'legion-legion-legion-906-tester','uncounted',1,3,'legion/LEGION-906','tester','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-907','a','merge',0,1,'legion-legion-legion-999-merger','open',1,3,'legion/LEGION-907','merger','Merge it.','2026-12-20T08:00:00Z','acme/widgets',7),
  ('LEGION-908','a','step',2,1,'legion-legion-legion-908-tester','open',1,3,'legion/LEGION-908-other','tester','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-912','a','step',2,1,'legion-legion-legion-912-tester','open',1,3,'legion/LEGION-912','tester','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-913','a','step',2,1,'legion-legion-legion-913-tester','open',1,3,'legion/LEGION-913','tester','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-921','a','step',2,1,'legion-legion-legion-921-tester','open',1,3,'legion/LEGION-921','tester','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-922','a','step',2,1,'legion-legion-legion-922-tester','open',1,3,'legion/LEGION-922','tester','Test it.','2026-12-20T08:00:00Z',null,null),
  ('LEGION-922','a','step',3,1,'legion-legion-legion-922-reviewer','open',1,5,'legion/LEGION-922','reviewer','Review it.','2026-12-20T08:00:00Z',null,null);
insert into pull_requests (issue,repo,number,branch,head_sha,head_updated_at,failing,fix_attempts,blocked_attempts,check_runs,generation,snapshot,head_counted,state)
values ('LEGION-907','acme/widgets',7,'legion/LEGION-907','0123456789abcdef','2026-12-20T08:00:00Z','[]',0,0,'[]',1,'','','merged');
insert into claims (token,project,tree,issue,role,generation,session,session_file,state,launch_failures,prompt_failures,prompt_retires,uncertain_streak)
values ('legion-legion-legion-921-tester','legion','LEGION-921','LEGION-921','tester',1,'ses-921','','failed',3,0,0,0);
insert into core_obligation_tables (core,project,state) values ('workflow','LEGION', jsonb_build_object('Table', jsonb_build_object(
  'Entries', jsonb_build_array(
    jsonb_build_object('ID', jsonb_build_object('Kind','start','Subject','LEGION-910/a/2/tester/agent-wait','Episode',4)),
    jsonb_build_object('ID', jsonb_build_object('Kind','start','Subject','LEGION-911/a/2/tester/agent-wait','Episode',4)),
    jsonb_build_object('ID', jsonb_build_object('Kind','step','Subject','LEGION-912/a/2/tester/3','Episode',6))),
  'Highest', jsonb_build_array(jsonb_build_object('Kind','start','Subject','LEGION-914/a/2/tester/agent-wait','Episode',7)),
  'LastEffect', 0), 'Issues', null));
insert into core_live_obligations (core,project,issue,generation,kind,subject,episode)
values ('workflow','LEGION','LEGION-911',1,'start','LEGION-911/a/2/tester/agent-wait',5),
  ('workflow','LEGION','LEGION-912',1,'step','LEGION-912/a/2/tester/3',6);
insert into core_subjects (core,subject,now,minted) values ('workflow','LEGION-914',0,3);
insert into outbox (kind,issue,payload,attempts,next_at,last_error)
values ('supervise','LEGION-913', jsonb_build_object('op','start','tree','LEGION-913','role','tester','generation',1,'entry',3,
  'phase','testing','planTask','a','task','Test it.','owedEffect',9,'obligationGeneration',1,
  'obligation', jsonb_build_object('kind','step','subject','LEGION-913/a/2/tester/3','episode',9)), 0, now(), '');
insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,held_from,hold_reason,repo,github_repo,default_branch)
values ('LEGION-915','LEGION-915','LEGION','two sinks','implementing',1,'in_progress','A915',1,null,null,'acme/widgets','acme/widgets','main'),
  ('LEGION-925','LEGION-925','LEGION','a stale hold of a plan of one task','held',1,'in_progress','A925',1,'implementing','plan-sinks',
    'acme/widgets','acme/widgets','main');
insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
select key, 1, 1, 'owner', 'plan-' || lower(key), 'legion-legion-' || lower(key) || '-architect', '2026-12-19T06:00:00Z'
from issues where key in ('LEGION-915', 'LEGION-925');
insert into plan_tasks (issue,generation,task,plan_version,block_text,state,hold_reason,running_kind,position,branch)
values ('LEGION-915',1,'a',1,'Make a.','running','','step',1,'legion/LEGION-915-a'),
  ('LEGION-915',1,'b',1,'Make b.','waiting','','',0,''),
  ('LEGION-925',1,'a',1,'Make the change.','running','','step',1,'legion/LEGION-925');
insert into plan_steps (issue,generation,task,position,role,type,agent)
select issue, 1, task, 1, 'implementer', 'implementation', 'implementer' from plan_tasks where issue in ('LEGION-915', 'LEGION-925');
`

type obsoleteHoldsPrecheckRow struct {
	condition string
	rows      int64
	issues    []string
}

func (r obsoleteHoldsPrecheckRow) String() string {
	return fmt.Sprintf("%s: %d %v", r.condition, r.rows, r.issues)
}

func obsoleteHoldsMigrations(t *testing.T) ([]migrations.Migration, int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	holds := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == obsoleteHoldsVersion })
	if holds < 1 {
		t.Fatalf("the obsolete holds migration and the schema before it must both be embedded: index %d", holds)
	}
	return all, holds
}

func runObsoleteHoldsPrecheck(t *testing.T, st *Store) []obsoleteHoldsPrecheckRow {
	t.Helper()
	text, err := os.ReadFile(obsoleteHoldsPrecheckSQL)
	if err != nil {
		t.Fatalf("read %s: %v", obsoleteHoldsPrecheckSQL, err)
	}
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, string(text))
	if err != nil {
		t.Fatalf("run %s: %v", obsoleteHoldsPrecheckSQL, err)
	}
	var got []obsoleteHoldsPrecheckRow
	for rows.Next() {
		var row obsoleteHoldsPrecheckRow
		if err := rows.Scan(&row.condition, &row.rows, &row.issues); err != nil {
			t.Fatalf("read a row of %s: %v", obsoleteHoldsPrecheckSQL, err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run %s: %v", obsoleteHoldsPrecheckSQL, err)
	}
	return got
}

func assertObsoleteHoldsPrecheck(t *testing.T, where string, got []obsoleteHoldsPrecheckRow, stops []string, want map[string][]string) {
	t.Helper()
	var wantRows []obsoleteHoldsPrecheckRow
	for _, stop := range stops {
		issues := want[stop]
		wantRows = append(wantRows, obsoleteHoldsPrecheckRow{condition: stop, rows: int64(len(issues)), issues: append([]string{}, issues...)})
	}
	if !slices.EqualFunc(got, wantRows, func(a, b obsoleteHoldsPrecheckRow) bool {
		return a.condition == b.condition && a.rows == b.rows && slices.Equal(a.issues, b.issues)
	}) {
		t.Fatalf("%s, the check answers\n%v\nwant\n%v", where, got, wantRows)
	}
}

func TestTheObsoleteHoldsPrecheckCountsEachStopOfItsMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, holds := obsoleteHoldsMigrations(t)
	stops := obsoleteHoldsStopMessages(all[holds].SQL)
	if len(stops) != 15 {
		t.Fatalf("the migration raises %d stops, want fifteen: %q", len(stops), stops)
	}
	st := emptyStore(t)
	if _, err := st.migrate(ctx, all[:holds]); err != nil {
		t.Fatalf("migrate to the schema of the release before: %v", err)
	}
	assertObsoleteHoldsPrecheck(t, "on an empty store", runObsoleteHoldsPrecheck(t, st), stops, nil)

	if _, err := st.Pool().Exec(ctx, obsoleteHoldsStopsFixture, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("seed one held issue for each stop: %v", err)
	}
	want := map[string][]string{}
	for i, stop := range stops {
		want[stop] = []string{fmt.Sprintf("LEGION-%d", 901+i)}
	}
	assertObsoleteHoldsPrecheck(t, "on one held issue for each stop", runObsoleteHoldsPrecheck(t, st), stops, want)

	met := map[string]bool{}
	for range stops {
		n, err := st.migrate(ctx, all[:holds+1])
		if err == nil || n != 0 {
			t.Fatalf("the migration applied %d migrations (%v) with the stops %v not met; want it to stop", n, err, stops)
		}
		at := slices.IndexFunc(stops, func(stop string) bool { return strings.Contains(err.Error(), stop+":") })
		if at < 0 {
			t.Fatalf("the migration stopped at no stop of its own: %v", err)
		}
		stop := stops[at]
		issue := obsoleteHoldsStopIssue.FindStringSubmatch(err.Error()[strings.Index(err.Error(), stop):])
		if issue == nil || !slices.Equal([]string{issue[1]}, want[stop]) || met[stop] {
			t.Fatalf("the migration stopped %v; want each stop once, at the issue the check counts for it (%v), after %v", err, want[stop], met)
		}
		met[stop] = true
		if _, err := st.Pool().Exec(ctx, `update issues set status = 'done' where key = $1`, issue[1]); err != nil {
			t.Fatal(err)
		}
	}
	assertObsoleteHoldsPrecheck(t, "with every stop cleared", runObsoleteHoldsPrecheck(t, st), stops, nil)
	if n, err := st.migrate(ctx, all[:holds+1]); err != nil || n != 1 {
		t.Fatalf("the migration over the ordinary holds applied %d migrations: %v; want it applied", n, err)
	}
}

func TestTheObsoleteHoldsMigrationStopsAtAStepPlaceItsPlanSkips(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, holds := obsoleteHoldsMigrations(t)
	st := emptyStore(t)
	if _, err := st.migrate(ctx, all[:holds]); err != nil {
		t.Fatalf("migrate to the schema of the release before: %v", err)
	}
	execAll(t, st,
		`insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,held_from,repo,github_repo,default_branch)
		 values ('LEGION-931','LEGION-931','LEGION','a plan that skips a place','held',1,'in_progress','A',1,'testing','acme/widgets','acme/widgets','main'),
			('LEGION-932','LEGION-932','LEGION','a place the plan holds','held',1,'in_progress','B',1,'testing','acme/widgets','acme/widgets','main')`,
		`insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
		 select key, 1, 1, 'owner', 'plan-' || lower(key), 'legion-legion-' || lower(key) || '-architect', '2026-12-19T06:00:00Z' from issues`,
		`insert into plan_tasks (issue,generation,task,plan_version,block_text,state,hold_reason,running_kind,position,branch)
		 values ('LEGION-931',1,'a',1,'Make the change.','held','','step',3,'legion/LEGION-931'),
			('LEGION-932',1,'a',1,'Make the change.','held','','step',2,'legion/LEGION-932')`,
		`insert into plan_steps (issue,generation,task,position,role,type,agent)
		 select t.issue, 1, 'a', s.position, s.role, s.type, s.role
		 from plan_tasks t cross join (values (1,'implementer','implementation'), (2,'tester','testing'), (4,'reviewer','review')) s (position, role, type)`,
	)
	stops := obsoleteHoldsStopMessages(all[holds].SQL)
	const place = "obsolete hold has no current line place"
	assertObsoleteHoldsPrecheck(t, "on a task at a place its plan skips", runObsoleteHoldsPrecheck(t, st), stops,
		map[string][]string{place: {"LEGION-931"}})
	if n, err := st.migrate(ctx, all[:holds+1]); err == nil || n != 0 ||
		!strings.Contains(err.Error(), place+": issue LEGION-931, generation 1, task a, kind step, position 3") {
		t.Fatalf("the migration over a task at a place its plan skips applied %d migrations: %v; want it stopped at %q naming LEGION-931 at position 3",
			n, err, place)
	}
	execAll(t, st, `update issues set status = 'done' where key = 'LEGION-931'`)
	if n, err := st.migrate(ctx, all[:holds+1]); err != nil || n != 1 {
		t.Fatalf("the migration over LEGION-932, held at a place its plan holds, applied %d migrations: %v; want it applied", n, err)
	}
	const released = `select jsonb_build_array(i.key, i.phase, i.held_from, i.hold_reason, t.state, t.hold_reason, t.running_kind, t.position)::text
		from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation where i.key = 'LEGION-932'`
	if got, want := rowsAsText(t, st, released), []string{`["LEGION-932", "testing", null, null, "running", "", "step", 2]`}; !slices.Equal(got, want) {
		t.Fatalf("after the migration, LEGION-932 and its task stand %v; want %v: released at its tester's step", got, want)
	}
}

func TestTheObsoleteHoldsMigrationStartsTheMergerOfAHeldMergeWhosePullRequestMerged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, holds := obsoleteHoldsMigrations(t)
	st := emptyStore(t)
	if _, err := st.migrate(ctx, all[:holds]); err != nil {
		t.Fatalf("migrate to the schema of the release before: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `
insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,held_from,repo,github_repo,default_branch)
select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'a held merge', 'held', 1, 'in_progress', 'A' || n, 1, 'merging', 'acme/widgets', 'acme/widgets', 'main'
from unnest(array[941, 942]) n;
insert into issue_holds (issue, held_at) select key, '2026-12-20T09:00:00Z' from issues;
insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
select key, 1, 1, 'owner', 'plan-' || lower(key), 'legion-legion-' || lower(key) || '-architect', '2026-12-19T06:00:00Z' from issues;
insert into plan_tasks (issue,generation,task,plan_version,block_text,state,hold_reason,running_kind,position,branch)
select issue, 1, 'a', 1, 'Make the change.', 'held', '', 'merge', 0, 'legion/' || issue from issue_plans;
insert into plan_steps (issue,generation,task,position,role,type,agent)
select t.issue, 1, 'a', s.position, s.role, s.type, s.role
from plan_tasks t cross join (values (1,'implementer','implementation'), (2,'reviewer','review')) s (position, role, type);
insert into step_starts (issue,task,kind,place,starts,claim,run,generation,entry,branch,role,entry_task,started_at,pr_repo,pr_number)
select issue, 'a', 'merge', 0, 1, 'legion-legion-' || lower(issue) || '-merger', 'open', 1, 3, 'legion/' || issue, 'merger', 'Merge it.',
  '2026-12-20T08:00:00Z', 'acme/widgets', substr(issue, 8)::integer from plan_tasks;
insert into pull_requests (issue,repo,number,branch,head_sha,head_updated_at,failing,fix_attempts,blocked_attempts,check_runs,generation,snapshot,head_counted,state)
select issue, 'acme/widgets', substr(issue, 8)::integer, 'legion/' || issue, '0123456789abcdef', '2026-12-20T08:00:00Z', '[]', 0, 0, '[]', 1, '', '',
  case when issue = 'LEGION-941' then 'merged' else 'open' end from plan_tasks;
`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("seed the two held merges: %v", err)
	}
	if n, err := st.migrate(ctx, all[:holds+1]); err != nil || n != 1 {
		t.Fatalf("the migration over the two held merges applied %d migrations: %v; want it applied", n, err)
	}
	const merges = `select jsonb_build_array(t.issue, t.state, p.state,
		(select count(*) from outbox o where o.issue=t.issue and o.kind='supervise' and o.payload @> jsonb_build_object(
			'op','start','role','merger','entry',3,'task','Merge it.','phase','merging','planTask','a','resendEntry',true)),
		(select string_agg(l.subject, ',') from core_live_obligations l where l.issue=t.issue and l.kind='step'))::text
		from plan_tasks t join pull_requests p on p.issue=t.issue order by t.issue`
	want := []string{
		`["LEGION-941", "running", "merged", 1, "LEGION-941/a/4/merger/3"]`,
		`["LEGION-942", "running", "open", 1, "LEGION-942/a/4/merger/3"]`,
	}
	if got := rowsAsText(t, st, merges); !slices.Equal(got, want) {
		t.Fatalf("after the migration, the held merges' tasks, merger starts and step obligations = %v; want %v", got, want)
	}
}

func TestTheObsoleteHoldsMigrationStopsAtAPlanThatRecordsNoNeeds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, holds := obsoleteHoldsMigrations(t)
	st := emptyStore(t)
	if _, err := st.migrate(ctx, all[:holds]); err != nil {
		t.Fatalf("migrate to the schema of the release before: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `
insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,issue_state,held_from,hold_reason,repo,github_repo,default_branch)
values ('LEGION-951','LEGION-951','LEGION','two sinks','implementing',1,'in_progress','A951',1,'',null,null,'acme/widgets','acme/widgets','main'),
  ('LEGION-952','LEGION-952','LEGION','one sink at its merge','merging',1,'in_progress','A952',1,'',null,null,'acme/widgets','acme/widgets','main'),
  ('LEGION-953','LEGION-953','LEGION','needs recorded','implementing',1,'in_progress','A953',1,'',null,null,'acme/widgets','acme/widgets','main'),
  ('LEGION-954','LEGION-954','LEGION','two sinks of a done issue','done',1,'done','A954',1,'done',null,null,'acme/widgets','acme/widgets','main'),
  ('LEGION-955','LEGION-955','LEGION','a stale hold of a plan of one task','held',1,'in_progress','A955',1,'','implementing','plan-sinks',
    'acme/widgets','acme/widgets','main');
insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
select key, 1, v, 'owner', 'plan-' || lower(key), 'legion-legion-' || lower(key) || '-architect', '2026-12-19T06:00:00Z'
from issues cross join (values (1), (2)) versions (v);
insert into plan_tasks (issue,generation,task,plan_version,block_text,state,running_kind,position,needs,branch)
values ('LEGION-951',1,'a',2,'Make a.','running','step',1,'{}','legion/LEGION-951-a'),
  ('LEGION-951',1,'b',2,'Make b.','waiting','',0,'{}',''),
  ('LEGION-952',1,'a',2,'Make a.','running','merge',0,'{}','legion/LEGION-952-a'),
  ('LEGION-952',1,'b',2,'Make b.','done','',0,'{}','legion/LEGION-952-b'),
  ('LEGION-953',1,'a',2,'Make a.','running','step',1,'{}','legion/LEGION-953-a'),
  ('LEGION-953',1,'b',2,'Make b.','waiting','',0,'{a}',''),
  ('LEGION-954',1,'a',2,'Make a.','done','',0,'{}','legion/LEGION-954-a'),
  ('LEGION-954',1,'b',2,'Make b.','done','',0,'{}','legion/LEGION-954-b'),
  ('LEGION-955',1,'a',2,'Make the change.','running','step',1,'{}','legion/LEGION-955');
insert into plan_steps (issue,generation,task,position,role,type,agent)
select issue, 1, task, 1, 'implementer', 'implementation', 'implementer' from plan_tasks;
insert into processed_events (source,event_id,processed_at)
values ('sinks-held-worker-lost','LEGION-955:1:implementer:legion-legion-legion-955-implementer:attempt-1','2026-12-20T09:00:00Z'),
  ('dispatch','LEGION-955:kept','2026-12-20T09:00:00Z');
`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("seed the plans: %v", err)
	}
	const stop = "plan of two or more tasks records no needs"
	assertObsoleteHoldsPrecheck(t, "on a plan that records no needs", runObsoleteHoldsPrecheck(t, st),
		obsoleteHoldsStopMessages(all[holds].SQL), map[string][]string{stop: {"LEGION-951"}})
	if n, err := st.migrate(ctx, all[:holds+1]); err == nil || n != 0 ||
		!strings.Contains(err.Error(), stop+": issue LEGION-951, generation 1, version 2, sinks a, b") {
		t.Fatalf("the migration over a plan of two tasks that records no needs applied %d migrations: %v; want it stopped at %q naming LEGION-951, generation 1, version 2 and its tasks a and b",
			n, err, stop)
	}
	execAll(t, st, `update issues set status = 'done' where key = 'LEGION-951'`)
	if n, err := st.migrate(ctx, all[:holds+1]); err != nil || n != 1 {
		t.Fatalf("the migration over the controls applied %d migrations: %v; want it applied", n, err)
	}
	if got, want := rowsAsText(t, st, `select jsonb_build_array(key, phase, held_from, hold_reason)::text from issues where key <> 'LEGION-951' order by key`), []string{
		`["LEGION-952", "merging", null, null]`,
		`["LEGION-953", "implementing", null, null]`,
		`["LEGION-954", "done", null, null]`,
		`["LEGION-955", "implementing", null, null]`,
	}; !slices.Equal(got, want) {
		t.Fatalf("after the migration, the controls stand %v; want %v", got, want)
	}
	if got, want := rowsAsText(t, st, `select source || ' ' || event_id from processed_events order by source, event_id`),
		[]string{"dispatch LEGION-955:kept"}; !slices.Equal(got, want) {
		t.Fatalf("after the migration, the marks are %v; want %v alone", got, want)
	}
}

func obsoleteHoldsStopMessages(migration string) []string {
	var stops []string
	for _, raise := range obsoleteHoldsStops.FindAllStringSubmatch(migration, -1) {
		stops = append(stops, raise[1])
	}
	return stops
}
