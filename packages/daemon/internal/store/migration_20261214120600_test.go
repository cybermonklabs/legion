package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The migration takes away each hold a release before wrote for a stopped task, and no other hold.
// LEGION-1, held task-stopped from implementing, goes back to implementing with no hold and no
// hold's time; LEGION-2, held task-stopped with no phase the record knows, stays held and loses its
// reason and its time. LEGION-3, held escalated from testing, and LEGION-4, held from reviewing for
// a failed claim, keep their holds and their times. The migration says it carries no way back, and
// a second run of the migrator applies nothing.
//
// The fault it catches is a migration that leaves a stopped task's hold in the copy, which every
// answer then serves as `holdReason` task-stopped (its control: the migration's statements left out,
// under which LEGION-1 and LEGION-2 stand as the release before left them).
func TestTheStoppedTaskMigrationTakesAwayOnlyTheHoldsOfAStop(t *testing.T) {
	t.Parallel()
	const version = 20261214120600
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq) values
			('LEGION-1', 'LEGION-1', 'LEGION', 'stopped at implementing', 'held', 'implementing', 'task-stopped', 1, 'in_progress', 'A', 1),
			('LEGION-2', 'LEGION-2', 'LEGION', 'stopped with no phase', 'held', null, 'task-stopped', 1, 'in_progress', 'B', 1),
			('LEGION-3', 'LEGION-3', 'LEGION', 'escalated', 'held', 'testing', 'escalated', 1, 'testing', 'C', 1),
			('LEGION-4', 'LEGION-4', 'LEGION', 'failed claim', 'held', 'reviewing', null, 1, 'needs_review', 'D', 1)`,
		`insert into issue_holds (issue, held_at) values ('LEGION-1', now()), ('LEGION-2', now()), ('LEGION-3', now()), ('LEGION-4', now())`)
	const standing = `select key || ' ' || phase || ' ' || coalesce(held_from, '-') || ' ' || coalesce(hold_reason, '-') || ' ' ||
		exists (select 1 from issue_holds h where h.issue = issues.key)::text from issues order by key`
	if got, want := rowsAsText(t, st, standing), []string{
		"LEGION-1 held implementing task-stopped true", "LEGION-2 held - task-stopped true",
		"LEGION-3 held testing escalated true", "LEGION-4 held reviewing - true",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the premise: the issues before the migration = %q, want %q", got, want)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want 1", applied)
	}
	if got, want := rowsAsText(t, st, standing), []string{
		"LEGION-1 implementing - - false", "LEGION-2 held - - false",
		"LEGION-3 held testing escalated true", "LEGION-4 held reviewing - true",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the issues after the migration = %q, want %q: a stop's hold goes, every other hold stays", got, want)
	}
	if applied := migrateThrough(t, st, version); applied != 0 {
		t.Fatalf("a second upgrade applied %d migrations, want 0", applied)
	}
	if _, err := migrations.WayBack(version); !errors.Is(err, migrations.ErrNoWayBack) {
		t.Fatalf("the way back of %d = %v, want ErrNoWayBack: its header says it carries none", version, err)
	}
}
