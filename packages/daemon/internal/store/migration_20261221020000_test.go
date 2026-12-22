package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// retroEndCausesVersion is the version of 20261221020000_retro_end_causes.
const retroEndCausesVersion = 20261221020000

// insertEndedRetro is a run_retros row of issue's run 1, opened and ended stopped by cause, as the
// workflow's end of a retro beside the merge writes it.
const insertEndedRetro = `insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by)
	values ($1, 1, $1, now(), now(), now(), now(), 'legion-legion-legion-208-implementer', now(), 'stopped', $2)`

// run_retros takes the two ends of a retro beside the merge that 20261221020000_retro_end_causes
// adds, 'restart' and 'merge_moved', beside the causes before it, and refuses a cause no release
// writes (the control that the check reads the cause at all). Its way back, run for the project
// LEGION on that seeded database, reads each row ended by one of the two as ended by the merger's
// return, keeps every other row as it was, and leaves the schema of the release before; the roll
// forward after it applies the migration again, which takes both causes again and keeps the rows the
// way back wrote. The store stops at that release: a later one moves the retro's columns to
// task_retros.
func TestTheRetroEndCausesAdmitTheRestartAndTheMoveOfTheMergeAndGoBackToAReturn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, retroEndCausesVersion)
	for issue, cause := range map[string]string{"LEGION-1": "restart", "LEGION-2": "merge_moved", "LEGION-3": "return", "LEGION-4": "bound"} {
		if _, err := st.pool.Exec(ctx, insertEndedRetro, issue, cause); err != nil {
			t.Fatalf("insert a row of %s ended by %s: %v", issue, cause, err)
		}
	}
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-5", "moved"); err == nil {
		t.Fatal("run_retros took a row ended by moved, a cause no release writes: the check reads no cause, so it proves nothing of the two it admits")
	}

	runTheWaysBack(t, openWayBackConn(t, st), retroEndCausesVersion-1, retroEndCausesVersion, "LEGION")
	if got, want := rowsAsText(t, st, `select issue || ' ' || ended_by from run_retros order by issue`), []string{
		"LEGION-1 return", "LEGION-2 return", "LEGION-3 return", "LEGION-4 bound",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the run_retros rows after the way back = %q, want %q: each row ended by restart or merge_moved read as a return, and every other row kept", got, want)
	}
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-6", "restart"); err == nil {
		t.Fatal("run_retros took a row ended by restart after the way back, which narrows the check to the release before's causes")
	}
	before := emptyStore(t)
	migrateThrough(t, before, retroEndCausesVersion-1)
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's: extra %q; missing %q", extra, missing)
	}

	migrateThrough(t, st, retroEndCausesVersion)
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-6", "restart"); err != nil {
		t.Fatalf("insert a row ended by restart after the roll forward: %v", err)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || ended_by from run_retros order by issue`), []string{
		"LEGION-1 return", "LEGION-2 return", "LEGION-3 return", "LEGION-4 bound", "LEGION-6 restart",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the run_retros rows after the roll forward = %q, want %q", got, want)
	}
}

// Each new cause and its end remain visible through RetroOfTask and RetrosOfRun, while
// OpenTaskRetrosOfIssue excludes the ended retro.
func TestTheTaskRetroReadsKeepEachNewEndCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	causes := map[string]record.RetroEndCause{"LEGION-1": record.RetroEndRestart, "LEGION-2": record.RetroEndMergeMoved}
	for issue, cause := range causes {
		if _, err := st.pool.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at) values ($1, 1, $1, now())`, issue); err != nil {
			t.Fatalf("insert the run of %s: %v", issue, err)
		}
		if _, err := st.pool.Exec(ctx, `insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by)
			values ($1, 1, 'a', $1, now(), now(), now(), 'legion-legion-legion-208-implementer', now(), 'stopped', $2)`, issue, string(cause)); err != nil {
			t.Fatalf("insert a retro of %s ended by %s: %v", issue, cause, err)
		}
	}
	records := record.NewStore()
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		for issue, cause := range causes {
			retro, err := records.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: issue, Generation: 1, Task: "a"})
			if err != nil {
				t.Errorf("read the retro of %s ended by %s: %v", issue, cause, err)
				continue
			}
			ofRun, err := records.RetrosOfRun(ctx, tx, issue, 1)
			if err != nil {
				t.Errorf("read the retros of %s's run ended by %s: %v", issue, cause, err)
				continue
			}
			open, err := records.OpenTaskRetrosOfIssue(ctx, tx, issue)
			if err != nil {
				t.Errorf("read the open retros of %s ended by %s: %v", issue, cause, err)
				continue
			}
			if retro == nil || retro.EndedBy != cause || retro.Outcome != record.RetroOutcomeStopped || retro.Open() ||
				len(ofRun) != 1 || ofRun[0].EndedBy != cause || len(open) != 0 {
				t.Errorf("the reads of %s = retro %+v, of its run %+v, open %+v; want its row ended stopped by %s, and no open retro", issue, retro, ofRun, open, cause)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
}
