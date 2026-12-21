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
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, waits); !reflect.DeepEqual(got, before) {
		t.Fatalf("migration changed held starts before the daemon could return them: %v", got)
	}
	const ops = `select kind || ':' || coalesce(payload->>'op', '') from outbox where issue in ('LEGION-801','LEGION-802') order by id`
	if got := rowsAsText(t, st, ops); !reflect.DeepEqual(got, []string{"supervise:step_stop", "supervise:start"}) {
		t.Fatalf("queued effects after migration = %v, want the real stop and start only", got)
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
