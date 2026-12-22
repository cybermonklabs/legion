package store

import (
	"reflect"
	"testing"
)

// 20261222134103_released_for_declared_wait marks every release for a wait that stands when it runs
// as one for declared waits, since the release that wrote it said no reason and returned it above
// the cap, and leaves every issue with no release mark unmarked. Its way back drops the column and
// leaves each release mark as the release before reads it.
func TestTheDeclaredWaitReleaseMigrationKeepsTheReturnOfEachStandingRelease(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, releasedForDeclaredWaitVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, released_for_wait_at) values
		('LEGION-911', 'LEGION-911', 'LEGION', 'released', 'implementing', 1, 'in_progress', 'A', 1, 'acme/widgets', 'acme/widgets', 'main',
			'2026-12-22T12:00:00Z'),
		('LEGION-912', 'LEGION-912', 'LEGION', 'holds its row', 'implementing', 1, 'in_progress', 'A', 1, 'acme/widgets', 'acme/widgets', 'main',
			null)`)
	applyVersion(t, st, releasedForDeclaredWaitVersion)
	if got, want := rowsAsText(t, st, `select key || ' ' || released_for_declared_wait from issues order by key`),
		[]string{"LEGION-911 true", "LEGION-912 false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the release reasons after the migration = %q, want %q: the standing release marked, the issue with no release not", got, want)
	}
	runTheWaysBack(t, openWayBackConn(t, st), releasedForDeclaredWaitVersion-1, releasedForDeclaredWaitVersion, "LEGION")
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.columns
		where table_name = 'issues' and column_name = 'released_for_declared_wait'`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the way back left %v of the migration's column, want none", got)
	}
	if got := rowsAsText(t, st, `select key || ' ' || (released_for_wait_at is not null) from issues order by key`); !reflect.DeepEqual(got,
		[]string{"LEGION-911 true", "LEGION-912 false"}) {
		t.Fatalf("the release marks after the way back = %q, want them as the release before wrote them", got)
	}
}
