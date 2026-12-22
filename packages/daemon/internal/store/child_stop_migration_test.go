package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestChildStopMigrationKeepsHeldStartsAndFinishesOnlyObsoleteEffects(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261221075151)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_owner, children_wait_children) values
		('LEGION-801', 'LEGION-801', 'LEGION', 'Owner plan', 'awaiting_children', 1, 'in_progress', 'A', 1,
		'reviewing', 'Review the owner plan', 'child open', now(), 'a', '{LEGION-811}'),
		('LEGION-802', 'LEGION-802', 'LEGION', 'Default task', 'awaiting_children', 1, 'in_progress', 'B', 1,
		'reviewing', 'Review the default task', 'child open', now(), 'default', '{LEGION-812}')`)
	execAll(t, st, planSQL("LEGION-801", "a:running:step:2")...)
	execAll(t, st, defaultPlanSQL("LEGION-802")...)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('phase_ended', 'LEGION-801', '{"role":"reviewer","from":"reviewing","to":"awaiting_children","reason":"child open"}', 0, now(), ''),
		('supervise', 'LEGION-802', '{"op":"retire_task","role":"reviewer","phase":"reviewing","entry":2,"generation":1}', 0, now(), ''),
		('supervise', 'LEGION-801', '{"op":"step_stop","role":"reviewer","phase":"reviewing","entry":1,"generation":1}', 0, now(), ''),
		('supervise', 'LEGION-802', '{"op":"start","role":"architect","generation":1}', 0, now(), '')`)
	const waits = `select to_jsonb(i)::text from issues i order by key`
	before := rowsAsText(t, st, waits)
	if len(before) != 2 {
		t.Fatalf("seeded %d issues with held starts, want 2", len(before))
	}
	// Only the child-stop migration runs: a later one, 20261222013829_branch_start_mark_removed,
	// drops issues.branch_started_generation, a key of every row read whole above.
	migrateThrough(t, st, 20261221075152)
	if got := rowsAsText(t, st, waits); !reflect.DeepEqual(got, before) {
		t.Fatalf("migration changed held starts before the daemon could return them: %v", got)
	}
	const ops = `select kind || ':' || coalesce(payload->>'op', '') from outbox where issue in ('LEGION-801','LEGION-802') order by id`
	if got := rowsAsText(t, st, ops); !reflect.DeepEqual(got, []string{"supervise:step_stop", "supervise:start"}) {
		t.Fatalf("queued effects after migration = %v, want the real stop and start only", got)
	}
}

func TestChildStopMigrationRetiresOnlyTheStoppedDelivery(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261221075151)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_owner)
		values ('LEGION-806', 'LEGION-806', 'LEGION', 'Parent', 'awaiting_children', 1, 'in_progress', 'A', 1,
		'implementing', 'Finish integration', 'child open', now(), 'default')`)
	execAll(t, st, defaultPlanSQL("LEGION-806")...)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, locator,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select 'legion-' || project || '-legion-806-' || agent, project, 'LEGION-806', 'LEGION-806', role, 5,
			agent, agent || '.jsonl', 'working', '{}'::jsonb, 0, 0, 0, 0
		from (values ('legion', 'implementer', 'implementer'), ('legion', 'implementer-2', 'implementer'),
			('legion', 'implementer-3', 'implementer'), ('legion', 'implementer-4', 'implementer'),
			('legion', 'implementer-5', 'implementer'), ('legion', 'implementer-6', 'implementer'),
			('other', 'implementer', 'implementer'), ('legion', 'reviewer', 'reviewer')) as a(project, agent, role)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, phase, role, generation, entry, queued_at, confirmed_at)
		select token, 'delivery', 'Do the step', case
			when role = 'reviewer' then '' when session in ('implementer-5', 'implementer-6') then 'step'
			else 'implementing' end,
			case session when 'implementer-5' then 'new-check' when 'implementer-6' then 'old-check' else '' end,
			case when session = 'implementer-4' then 2 else 1 end,
			case when session = 'implementer-3' then 3 else 2 end, now(), now()
		from claims where issue = 'LEGION-806'`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'supervise', 'LEGION-806', p, 0, now(), '' from (values
			('{"op":"retire_task","role":"implementer","phase":"implementing","entry":2,"generation":1}'::jsonb),
			('{"op":"retire_task","role":"implementer","claim":"legion-legion-legion-806-implementer-2","phase":"implementing","entry":2,"generation":1}'),
			('{"op":"retire_task","role":"implementer","claim":"legion-legion-legion-806-implementer-3","phase":"implementing","entry":2,"generation":1}'),
			('{"op":"retire_task","role":"implementer","claim":"legion-legion-legion-806-implementer-4","phase":"implementing","entry":2,"generation":1}'),
			('{"op":"retire_task","role":"old-check","claim":"legion-legion-legion-806-implementer-5","phase":"step","entry":2,"generation":1}'),
			('{"op":"retire_task","role":"old-check","claim":"legion-legion-legion-806-implementer-6","phase":"step","entry":2,"generation":1}'),
			('{"op":"retire_task","role":"reviewer","phase":"reviewing","entry":2,"generation":1}')) as rows(p)`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const claims = `select concat_ws(':', c.project, c.session, c.session_file, c.state,
		nullif(c.suspended_by, ''), (c.locator is not null)::text, d.delivery_id)
		from claims c left join pending_task_deliveries d on d.claim_token = c.token
		where c.issue = 'LEGION-806' order by c.token`
	want := []string{
		"legion:implementer:implementer.jsonl:working:true",
		"legion:implementer-2:implementer-2.jsonl:working:true",
		"legion:implementer-3:implementer-3.jsonl:working:true:delivery",
		"legion:implementer-4:implementer-4.jsonl:working:true:delivery",
		"legion:implementer-5:implementer-5.jsonl:working:true:delivery",
		"legion:implementer-6:implementer-6.jsonl:working:true",
		"legion:reviewer:reviewer.jsonl:working:true:delivery",
		"other:implementer:implementer.jsonl:working:true:delivery",
	}
	if got := rowsAsText(t, st, claims); !reflect.DeepEqual(got, want) {
		t.Fatalf("claims after migrating the stopped phase's deliveries = %v, want %v", got, want)
	}
}

func TestTerminalChildWaitCanReconstructWorkFromItsTask(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const wait = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_owner)
		values ($1, $1, 'LEGION', 'Saved start', 'awaiting_children', 1, 'in_progress', 'A', 1,
		$2, '', '', now(), 'default')`
	for start, key := range map[string]string{"retro": "LEGION-803", "merging": "LEGION-804"} {
		if _, err := st.Pool().Exec(t.Context(), wait, key, start); err != nil {
			t.Fatalf("store a report-derived %s start: %v", start, err)
		}
	}
	_, err := st.Pool().Exec(t.Context(), wait, "LEGION-805", "testing")
	var constraint *pgconn.PgError
	if !errors.As(err, &constraint) || (constraint.ConstraintName != "issues_children_wait_task_check" &&
		constraint.ConstraintName != "issues_children_wait_reason_check") {
		t.Fatalf("an ordinary testing wait without text and reason returned %v, want a wait payload constraint", err)
	}
}
