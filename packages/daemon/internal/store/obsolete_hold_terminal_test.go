package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Omitting the holds migration leaves both terminal tasks held even after the native terminal
// wait schema is in place. The migration releases each at its place, the retro before its merge
// and the merge whose retro walks beside it, with an ordinary start: the core's start for its
// agent (plan_tasks.agent_wait_effect, the open start obligation <issue>/<task>/<place>/<role>/agent-wait
// and its three points), dated from the issue's hold where one stands. It writes no wait on the
// children, creates no run, entry or delivery, moves neither historical fence (moved_at,
// children_waited_at) and leaves a real child wait as it stands. Before, it wrote a wait on the
// children for each terminal place in place of its start.
func TestObsoleteHoldMigrationStartsUnenteredTerminalPlaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	terminal := slices.IndexFunc(all, func(m migrations.Migration) bool {
		return strings.HasSuffix(m.Name, "_terminal_children_wait.up.sql")
	})
	holds := slices.IndexFunc(all, func(m migrations.Migration) bool {
		return strings.HasSuffix(m.Name, "_obsolete_holds.up.sql")
	})
	if terminal < 0 || holds <= terminal {
		t.Fatalf("need the real terminal child wait schema before obsolete holds: migration indices %d and %d", terminal, holds)
	}
	if _, err := st.migrate(ctx, all[:terminal]); err != nil {
		t.Fatalf("migrate to the schema that still holds the terminal work: %v", err)
	}

	execAll(t, st,
		`insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,
			held_from,hold_reason,moved_at,children_waited_at,repo,github_repo,default_branch)
		 values ('LEGION-801','LEGION-801','LEGION','serial retro','held',1,'in_progress','A',1,
			'retro','children','2026-12-19T09:04:00Z','2026-12-19T09:00:00Z','acme/widgets','acme/widgets','main'),
			('LEGION-802','LEGION-802','LEGION','retro beside merge','held',1,'in_progress','B',1,
			'merging','children','2026-12-19T10:14:00Z',null,'acme/widgets','acme/widgets','main')`,
		`insert into issue_holds (issue,held_at) values ('LEGION-801','2026-12-19T09:03:00Z')`,
		`insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq,
			children_wait_start,children_wait_owner,children_wait_task,children_wait_reason,children_wait_since,
			children_wait_children,children_waited_at)
		 values ('LEGION-803','LEGION-803','LEGION','real child wait','awaiting_children',1,'in_progress','C',1,
			'testing','verify','Test the change.','The child is still open.','2026-12-19T08:00:00Z',
			array['LEGION-804'],'2026-12-19T08:00:00Z')`,
		`insert into dispatch_issues (key,project,status,dispatch_seq,parent)
		 values ('LEGION-804','LEGION','in_progress',1,'LEGION-803')`,
		`insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
		 select key,1,1,'owner','plan-' || lower(key),'legion-legion-' || lower(key) || '-architect','2026-12-19T06:00:00Z'
		 from issues where key in ('LEGION-801','LEGION-802','LEGION-803')`,
		`insert into plan_tasks (issue,generation,task,plan_version,block_text,state,hold_reason,running_kind,position,branch)
		 values ('LEGION-801',1,'serial',1,'Make the change.','held','children','retro',0,'legion/LEGION-801'),
			('LEGION-802',1,'beside',1,'Make the change.','held','children','merge',0,'legion/LEGION-802'),
			('LEGION-803',1,'verify',1,'Verify the change.','running','','step',2,'legion/LEGION-803')`,
		`insert into plan_steps (issue,generation,task,position,role,type,agent)
		 select issue,generation,task,1,'implementer','implementation','implementer' from plan_tasks
		 union all
		 select issue,generation,task,2,case when task='verify' then 'tester' else 'reviewer' end,
			case when task='verify' then 'testing' else 'review' end,
			case when task='verify' then 'tester' else 'reviewer' end from plan_tasks`,
		`insert into run_retros (issue,generation,tree,started_at,retro_beside_merge)
		 values ('LEGION-801',1,'LEGION-801','2026-12-19T06:00:00Z',false),
			('LEGION-802',1,'LEGION-802','2026-12-19T06:00:00Z',true)`,
		`insert into phases (issue,role,claim,handoff_commit,verdict,handoff_record,handoff_version,
			handoff_report,handoff_session,completed_at,step_task,step_place)
		 select t.issue,'reviewer','legion-legion-' || lower(t.issue) || '-reviewer','reviewed-head','','review-1',1,
			'{}','review-session',i.moved_at,t.task,2
		 from plan_tasks t join issues i on i.key=t.issue where t.task in ('serial','beside')`,
	)
	const places = `select jsonb_build_array(i.key,i.phase,i.held_from,i.hold_reason,t.state,t.hold_reason,t.running_kind,t.position,
		i.children_wait_owner,i.children_wait_start,i.children_wait_task,i.children_wait_reason,
		to_char(i.children_wait_since at time zone 'UTC','YYYY-MM-DD HH24:MI:SS.US'),i.children_wait_children,
		to_char(i.children_waited_at at time zone 'UTC','YYYY-MM-DD HH24:MI:SS.US'))::text
		from issues i join plan_tasks t on (t.issue,t.generation)=(i.key,i.generation)
		where i.key in ('LEGION-801','LEGION-802') order by i.key`
	wantHeld := []string{
		`["LEGION-801", "held", "retro", "children", "held", "children", "retro", 0, null, null, null, null, null, null, "2026-12-19 09:00:00.000000"]`,
		`["LEGION-802", "held", "merging", "children", "held", "children", "merge", 0, null, null, null, null, null, null, null]`,
	}
	wantReleased := []string{
		`["LEGION-801", "retro", null, null, "running", "", "retro", 0, null, null, null, null, null, null, "2026-12-19 09:00:00.000000"]`,
		`["LEGION-802", "merging", null, null, "running", "", "merge", 0, null, null, null, null, null, null, null]`,
	}
	// Each released task's wait for its agent, on the one start obligation of its issue: its mark
	// names that obligation's episode, LEGION-801's wait is dated at its issue's hold, and
	// LEGION-802, with no hold time, is dated at the migration's own moment.
	const starts = `select jsonb_build_array(t.issue,t.step_wait,t.agent_wait_effect=l.episode,l.subject,
		case when t.issue='LEGION-801' then to_char(t.step_wait_since at time zone 'UTC','YYYY-MM-DD HH24:MI:SS.US')
			else (t.step_wait_since is not null)::text end,
		(select count(*) from outbox o where o.kind='core_point'
			and o.payload->'obligation' @> jsonb_build_object('kind','start','subject',l.subject,'episode',l.episode)))::text
		from plan_tasks t join core_live_obligations l on (l.core,l.issue,l.kind)=('workflow',t.issue,'start')
		where t.issue in ('LEGION-801','LEGION-802') order by t.issue`
	wantStarts := []string{
		`["LEGION-801", "agent", true, "LEGION-801/serial/3/implementer/agent-wait", "2026-12-19 09:03:00.000000", 3]`,
		`["LEGION-802", "agent", true, "LEGION-802/beside/3/merger/agent-wait", "true", 3]`,
	}
	const retained = `select jsonb_build_object(
		'child_wait', (select to_jsonb(i) from issues i where key='LEGION-803'),
		'child_task', (select to_jsonb(t) from plan_tasks t where issue='LEGION-803'),
		'child', (select to_jsonb(d) from dispatch_issues d where key='LEGION-804'),
		'line', (select jsonb_agg(to_jsonb(s) order by s.issue,s.task,s.position) from plan_steps s),
		'reports', (select jsonb_agg(to_jsonb(p) order by p.issue) from phases p),
		'run_modes', (select jsonb_agg(to_jsonb(r) order by r.issue) from run_retros r),
		'movement_clocks', (select jsonb_agg(moved_at order by key) from issues where key in ('LEGION-801','LEGION-802')),
		'pull_requests', (select jsonb_agg(to_jsonb(p) order by p.repo,p.number) from pull_requests p),
		'hold_clock', (select jsonb_agg(to_jsonb(h) order by h.issue) from issue_holds h))::text`
	const workerWrites = `select jsonb_build_array(
		(select count(*) from step_starts), (select count(*) from phases where entry>0),
		(select count(*) from pending_task_deliveries), (select count(*) from outbox where kind in ('supervise','core_point')),
		(select count(*) from core_subjects), (select count(*) from core_effects), (select count(*) from core_live_obligations))::text`
	check := func(where, query string, want []string) {
		t.Helper()
		if got := rowsAsText(t, st, query); !slices.Equal(got, want) {
			t.Fatalf("%s = %v; want %v", where, got, want)
		}
	}

	// Apply the actual schema relaxation, omitting only the holds conversion. Both held tasks
	// must still be visible so the conversion assertions cannot pass on an empty fixture.
	if n, err := st.migrate(ctx, all[:holds]); err != nil || n < 1 {
		t.Fatalf("apply ordered migrations through the terminal wait schema: %d, %v", n, err)
	}
	check("with the holds migration omitted", places, wantHeld)
	wantRetained := rowsAsText(t, st, retained)
	if got := rowsAsText(t, st, `select key from issues where children_wait_owner='verify' and children_wait_start='testing'`); !slices.Equal(got, []string{"LEGION-803"}) {
		t.Fatalf("native wait control = %v; want LEGION-803 holding verify's testing start", got)
	}
	wantWrites := []string{"[0, 0, 0, 0, 0, 0, 0]"}
	check("worker writes before holds conversion", workerWrites, wantWrites)
	check("starts before holds conversion", starts, nil)
	// The two start obligations, their six points and their issues' two counters, and no run, entry,
	// delivery, queued start or owed entry.
	wantStarted := []string{"[0, 0, 0, 6, 2, 0, 2]"}
	applyAndCheck := func(where string, count int) {
		t.Helper()
		if n, err := st.migrate(ctx, all[:holds+1]); err != nil || n != count {
			t.Fatalf("%s: apply holds migration = %d, %v; want %d, nil", where, n, err, count)
		}
		check(where+": released places", places, wantReleased)
		check(where+": ordinary starts", starts, wantStarts)
		check(where+": unrelated state and retained reports", retained, wantRetained)
		check(where+": worker writes", workerWrites, wantStarted)
	}
	applyAndCheck("first apply", 1)
	applyAndCheck("second normal deploy", 0)
	wayBack, err := migrations.WayBack(all[holds].Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the holds migration's way back: %v", err)
	}
	applyAndCheck("re-armed roll-forward", 1)
}
