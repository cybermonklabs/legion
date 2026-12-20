package store

import (
	"context"
	"reflect"
	"testing"
)

// retroEndCausesVersion is the version of 20261220065920_retro_end_causes.
const retroEndCausesVersion = 20261220065920

// run_retros takes the two ends of a retro beside the merge that 20261220065920_retro_end_causes
// adds, 'restart' and 'merge_moved', beside the causes before it, and refuses a cause no release
// writes (the control that the check reads the cause at all). Its way back reads each row ended by
// one of the two as ended by the merger's return, keeps every other row as it was, and leaves the
// schema of the release before.
func TestTheRetroEndCausesAdmitTheRestartAndTheMoveOfTheMergeAndGoBackToAReturn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const row = `insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by)
		values ($1, 1, $1, now(), now(), now(), now(), 'legion-legion-legion-208-implementer', now(), 'stopped', $2)`
	for issue, cause := range map[string]string{"LEGION-1": "restart", "LEGION-2": "merge_moved", "LEGION-3": "return", "LEGION-4": "bound"} {
		if _, err := st.pool.Exec(ctx, row, issue, cause); err != nil {
			t.Fatalf("insert a row of %s ended by %s: %v", issue, cause, err)
		}
	}
	if _, err := st.pool.Exec(ctx, row, "LEGION-5", "moved"); err == nil {
		t.Fatal("run_retros took a row ended by moved, a cause no release writes: the check reads no cause, so it proves nothing of the two it admits")
	}

	runTheWaysBack(t, openWayBackConn(t, st), retroEndCausesVersion-1, 0)
	if got, want := rowsAsText(t, st, `select issue || ' ' || ended_by from run_retros order by issue`), []string{
		"LEGION-1 return", "LEGION-2 return", "LEGION-3 return", "LEGION-4 bound",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the run_retros rows after the way back = %q, want %q: each row ended by restart or merge_moved read as a return, and every other row kept", got, want)
	}
	before := emptyStore(t)
	migrateThrough(t, before, retroEndCausesVersion-1)
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's: extra %q; missing %q", extra, missing)
	}
}
