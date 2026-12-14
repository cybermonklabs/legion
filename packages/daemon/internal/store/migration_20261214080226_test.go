package store

import (
	"reflect"
	"testing"
)

const lingerAndPromotionDeletedRelease = "the release that deletes the linger and the promotion"

// lingerRows is every row the migration and its way back rewrite, in one sorted list: each queued
// row's kind, payload and whether it is due, and each processed outbox event.
const lingerRows = `select o.kind || ' ' || o.payload::text || ' due:' || (o.next_at <= now())::text from outbox o
	union all select 'processed ' || p.event_id from processed_events p where p.source = 'outbox'
	order by 1`

// The migration carries a lingering tree's queued rows into the close that replaces the linger:
// its linger_close row becomes a close_tree row due at once, the tree closes and workspace removals
// name treeClose, the processed close is renamed, and the hand-over status row goes. Its way back
// writes them back in the earlier release's words, gives the root with a close still queued a
// linger that ends at the rollback, and puts back the column and the table that release reads; the
// roll forward then applies the migration again.
func TestTheLingerDeletionCarriesTheQueuedClosesAndRollsBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerAndPromotionDeletedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'done', 1, 'done', 'A', 1, now() + interval '72 hours'),
			('LEGION-2', 'LEGION-1', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'B', 1, null)`,
		`insert into handovers (issue, tree, linger_generation) values ('LEGION-2', 'LEGION-1', 1)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token) values
			('linger_close', 'LEGION-1', '{"generation":1}', 0, now() + interval '72 hours', '', ''),
			('supervise', 'LEGION-2', '{"op":"tree_close","tree":"LEGION-1","role":"implementer","generation":1,"linger":1}', 0, now(), '', ''),
			('workspace_remove', 'LEGION-2', '{"linger":1,"tree":"LEGION-1"}', 0, now(), '', ''),
			('dispatch_status', 'LEGION-2', '{"kind":"hand-over","status":"todo","observedStatus":"in_progress","handOverTree":"LEGION-1","handOverLinger":1}', 0, now(), '', '')`,
		`insert into processed_events (source, event_id) values ('outbox', 'linger:LEGION-9:2'), ('dispatch', 'linger:kept')`,
	)
	before := rowsAsText(t, st, lingerRows)

	if got := migrateThrough(t, st, lingerAndPromotionDeletedVersion); got != 1 {
		t.Fatalf("the upgrade applied %d migrations, want this one", got)
	}
	carried := []string{
		`close_tree {"generation": 1} due:true`,
		"processed close-tree:LEGION-9:2",
		`supervise {"op": "tree_close", "role": "implementer", "tree": "LEGION-1", "treeClose": 1, "generation": 1} due:true`,
		`workspace_remove {"tree": "LEGION-1", "treeClose": 1} due:true`,
	}
	if got := rowsAsText(t, st, lingerRows); !reflect.DeepEqual(got, carried) {
		t.Fatalf("the rows after the upgrade = %q, want %q", got, carried)
	}
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and (table_name = 'issues' and column_name = 'linger_until' or table_name = 'handovers')`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("linger_until and handovers columns after the upgrade = %v, want none", got)
	}

	back := wayBackOf(t, lingerAndPromotionDeletedVersion, lingerAndPromotionDeletedRelease)
	for range 2 {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("the way back: %v", err)
		}
		if got := timesRecorded(t, st, lingerAndPromotionDeletedVersion); got != 0 {
			t.Fatalf("version rows after the way back = %d, want none", got)
		}
		if got := rowsAsText(t, st, `select key || ' ' || (linger_until is not null and linger_until <= now())::text from issues order by key`); !reflect.DeepEqual(got,
			[]string{"LEGION-1 true", "LEGION-2 false"}) {
			t.Fatalf("lingers after the way back = %v, want the root's ended at the rollback and none on the child", got)
		}
		if got := rowsAsText(t, st, `select count(*)::text from handovers`); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("handovers after the way back = %v, want the table back and empty", got)
		}
	}
	wantBack := []string{
		`linger_close {"generation": 1} due:true`,
		"processed linger:LEGION-9:2",
		`supervise {"op": "tree_close", "role": "implementer", "tree": "LEGION-1", "linger": 1, "generation": 1} due:true`,
		`workspace_remove {"tree": "LEGION-1", "linger": 1} due:true`,
	}
	if got := rowsAsText(t, st, lingerRows); !reflect.DeepEqual(got, wantBack) {
		t.Fatalf("the rows after the way back = %q, want %q (the hand-over status row of %q does not come back)", got, wantBack, before)
	}

	if got := migrateThrough(t, st, lingerAndPromotionDeletedVersion); got != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", got)
	}
	if got := rowsAsText(t, st, lingerRows); !reflect.DeepEqual(got, carried) {
		t.Fatalf("the rows after the roll forward = %q, want %q", got, carried)
	}
}

func TestLingerDeletionRollbackKeepsLeftRootsOutOfWorkflow(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerAndPromotionDeletedVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-10', 'LEGION-10', 'LEGION', 'parked', 'done', 1, 'backlog', 'A', 1),
			('LEGION-11', 'LEGION-11', 'LEGION', 'closed', 'done', 1, 'done', 'A', 1),
			('LEGION-12', 'LEGION-12', 'LEGION', 'operator parked', 'done', 1, 'backlog', 'A', 1),
			('LEGION-13', 'LEGION-13', 'LEGION', 'operator closed', 'done', 1, 'done', 'A', 1),
			('LEGION-14', 'LEGION-14', 'LEGION', 'live', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into tree_lifecycles (project, tree, epoch, authority) values
			('legion', 'LEGION-10', 1, 'workflow'), ('legion', 'LEGION-11', 1, 'workflow'),
			('legion', 'LEGION-12', 1, 'operator'), ('legion', 'LEGION-13', 1, 'operator'),
			('legion', 'LEGION-14', 1, 'workflow')`,
		`insert into processed_events (source, event_id) values
			('outbox', 'close-tree:LEGION-11:1'), ('outbox', 'close-tree:LEGION-13:1')`,
	)
	if err := runWayBack(t, st, wayBackOf(t, lingerAndPromotionDeletedVersion, lingerAndPromotionDeletedRelease)); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	want := []string{"LEGION-10 true", "LEGION-11 true", "LEGION-12 false", "LEGION-13 false", "LEGION-14 false"}
	if got := rowsAsText(t, st, `select key || ' ' || (linger_until is not null and linger_until <= now())::text from issues order by key`); !reflect.DeepEqual(got, want) {
		t.Fatalf("roots with an ended linger after rollback = %v, want %v", got, want)
	}
}

func TestLingerDeletionKeepsStepRunWitnessCompatible(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerAndPromotionDeletedVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
		('LEGION-20', 'LEGION-20', 'LEGION', 'left', 'done', 1, 'done', 'A', 1, now()),
		('LEGION-21', 'LEGION-21', 'LEGION', 'live', 'implementing', 1, 'in_progress', 'A', 1, null)`)
	query := `select key || ' ' || coalesce(step_run_witness(key, tree)->>'lingers', '<missing>') from issues order by key`
	want := []string{"LEGION-20 true", "LEGION-21 false"}
	if got := rowsAsText(t, st, query); !reflect.DeepEqual(got, want) {
		t.Fatalf("witness before migration = %v, want %v", got, want)
	}
	migrateThrough(t, st, lingerAndPromotionDeletedVersion)
	if got := rowsAsText(t, st, query); !reflect.DeepEqual(got, want) {
		t.Fatalf("witness after migration = %v, want %v for the existing roll-forward reader", got, want)
	}
}
