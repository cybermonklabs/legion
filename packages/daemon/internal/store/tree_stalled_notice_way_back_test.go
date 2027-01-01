package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

const treeStalledNoticeWayBackSQL = "tree_stalled_notice_way_back.sql"

// TestTheTreeStalledNoticeWayBackLeavesNoArchitectNoticeTheReleaseBeforeRefuses runs the step of a rollback below
// the release that tells a root's architect its tree has stopped. The release before knows no notice of that kind
// for an architect, so it retries such a queued row for good and its state read of the project fails. The way back
// deletes those rows of the project that rolls back and clears their roots' quiet-tree markers, so the release
// before tells the controller of a tree that is still quiet. Every other row, marker and project stays as it was,
// and a second run changes nothing.
func TestTheTreeStalledNoticeWayBackLeavesNoArchitectNoticeTheReleaseBeforeRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, moved_at, tree_stalled_told_at)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'told', 'admitted', 1, 'todo', 'A', 1, now() - interval '8 hours', now() - interval '8 hours'),
		        ('LEGION-209', 'LEGION-209', 'LEGION', 'other notice', 'admitted', 1, 'todo', 'B', 2, now() - interval '9 hours', now() - interval '9 hours'),
		        ('LEGION-210', 'LEGION-210', 'LEGION', 'leftover', 'admitted', 1, 'todo', 'C', 3, now() - interval '9 hours', now() - interval '9 hours'),
		        ('OTHER-1', 'OTHER-1', 'OTHER', 'other project', 'admitted', 1, 'todo', 'A', 1, now() - interval '8 hours', now() - interval '8 hours'),
		        ('LEGIONX-1', 'LEGIONX-1', 'LEGIONX', 'lookalike', 'admitted', 1, 'todo', 'A', 1, now() - interval '8 hours', now() - interval '8 hours')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		 values ('notice', 'LEGION-208', '{"kind":"tree-stalled","role":"architect","reason":"LEGION-208 has stopped."}', 3, now() + interval '5 minutes', 'refused'),
		        ('notice', 'LEGION-209', '{"kind":"worker-died","role":"implementer"}', 0, now(), ''),
		        ('controller_notice', 'LEGION-210', '{"kind":"tree-stalled","reason":"LEGION-210 has stopped."}', 0, now(), ''),
		        ('notice', 'OTHER-1', '{"kind":"tree-stalled","role":"architect","reason":"OTHER-1 has stopped."}', 0, now(), ''),
		        ('notice', 'LEGIONX-1', '{"kind":"tree-stalled","role":"architect","reason":"LEGIONX-1 has stopped."}', 0, now(), '')`)
	outbox := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select issue || ': ' || kind || ': ' || (payload->>'kind') from outbox order by issue, kind`)
	}
	markers := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select key || ': ' || coalesce((tree_stalled_told_at = moved_at)::text, 'null') from issues order by key`)
	}
	kept := []string{"LEGION-209: notice: worker-died", "LEGION-210: controller_notice: tree-stalled",
		"LEGIONX-1: notice: tree-stalled", "OTHER-1: notice: tree-stalled"}
	if got, want := outbox(), append([]string{"LEGION-208: notice: tree-stalled"}, kept...); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox before the way back = %v, want %v", got, want)
	}
	wantMarkers := []string{"LEGION-208: null", "LEGION-209: true", "LEGION-210: true", "LEGIONX-1: true", "OTHER-1: true"}

	statement := procedureSQL(t, treeStalledNoticeWayBackSQL, "LEGION")
	for i, wantCleared := range []int64{1, 0} {
		run := i + 1
		tag, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the tree-stalled notice way back: %v", run, err)
		}
		if tag.RowsAffected() != wantCleared {
			t.Errorf("run %d cleared %d markers, want %d", run, tag.RowsAffected(), wantCleared)
		}
		if got := outbox(); !reflect.DeepEqual(got, kept) {
			t.Errorf("outbox after run %d = %v, want %v: only LEGION's architect notice of a stopped tree goes", run, got, kept)
		}
		if got := markers(); !reflect.DeepEqual(got, wantMarkers) {
			t.Errorf("quiet-tree markers after run %d = %v, want %v: only the dropped notice's root is cleared", run, got, wantMarkers)
		}
	}
}
