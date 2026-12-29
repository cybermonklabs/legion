package store

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const retroEndCausesVersion = 20261221020000
const lastVersionWithRetroBounds = 20261228153526 - 1

const insertEndedRetro = `insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by)
	values ($1, 1, $1, now(), now(), now(), now(), 'legion-legion-legion-208-implementer', now(), 'stopped', $2)`

func TestTheRetroEndCausesAdmitTheRestartAndTheMoveOfTheMergeAndGoBackToAReturn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, lastVersionWithRetroBounds)
	for issue, cause := range map[string]string{"LEGION-1": "restart", "LEGION-2": "merge_moved", "LEGION-3": "return", "LEGION-4": "bound"} {
		if _, err := st.pool.Exec(ctx, insertEndedRetro, issue, cause); err != nil {
			t.Fatalf("insert a row of %s ended by %s: %v", issue, cause, err)
		}
	}
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-5", "moved"); err == nil {
		t.Fatal("run_retros took a row ended by moved, a cause no release writes: the check reads no cause, so it proves nothing of the two it admits")
	}
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-3', 1, 1, 'owner', 'plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, does_not_merge)
		 values ('LEGION-3', 1, 'docs', 1, 'Read the guide.', 'waiting', true),
		   ('LEGION-3', 1, 'code', 1, 'Change the code.', 'waiting', false)`,
		`insert into retained_task_roles (issue, generation, task, member, role, type, agent)
		 values ('LEGION-3', 1, 'code', row(1, false), 'implementer', 'implementation', 'implementer')`,
		`insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
		 values ('LEGION-3', 1, 'code', 'LEGION-3', now(), now(), now(), 'legion-legion-legion-3-implementer', 0, now(), 'passed', 'report')`)

	runTheWaysBack(t, openWayBackConn(t, st), retroEndCausesVersion-1, lastVersionWithRetroBounds, "LEGION")
	const endedCauses = `select issue || ' ' || ended_by from run_retros order by issue`
	if got, want := rowsAsText(t, st, endedCauses), []string{
		"LEGION-1 return", "LEGION-2 return", "LEGION-3 return", "LEGION-4 bound",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the run_retros rows after the way back = %q, want %q: each row ended by restart or merge_moved read as a return, and every other row kept", got, want)
	}
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-6", "restart"); err == nil {
		t.Fatal("run_retros took a row ended by restart after the way back, which narrows the check to the release before's causes")
	}
	before := emptyStore(t)
	migrateThrough(t, before, retroEndCausesVersion-1)
	applyNoWayBackAbove(t, before, retroEndCausesVersion-1)
	if got, want := slices.DeleteFunc(slices.DeleteFunc(schemaShape(t, st), severalMergesRollbackResidue), cancelledCloseSeqKept), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", extra, missing)
	}

	migrateThrough(t, st, lastVersionWithRetroBounds)
	records := record.NewStore()
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		plan, err := records.Plan(ctx, tx, "LEGION-3", 1)
		if err != nil {
			return err
		}
		if got := plan.MergingTasks(); !slices.Equal(got, []string{"code"}) {
			t.Errorf("tasks that merge after roll-forward = %v; want code only, with docs still opted out", got)
		}
		retro, err := records.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: "LEGION-3", Generation: 1, Task: "code"})
		if err != nil {
			return err
		}
		if retro == nil || retro.Outcome != record.RetroOutcomePassed || retro.EndedBy != record.RetroEndReport {
			t.Errorf("code's retro after roll-forward = %+v; want its passed report retained", retro)
		}
		return nil
	}); err != nil {
		t.Fatalf("read plan and completed retro after the roll-forward: %v", err)
	}
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-6", "restart"); err != nil {
		t.Fatalf("insert a row ended by restart after the roll forward: %v", err)
	}
	if got, want := rowsAsText(t, st, endedCauses), []string{
		"LEGION-1 return", "LEGION-2 return", "LEGION-3 return", "LEGION-4 bound", "LEGION-6 restart",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the run_retros rows after the roll forward = %q, want %q", got, want)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate to the current schema: %v", err)
	}
	if got, want := rowsAsText(t, st, endedCauses), []string{
		"LEGION-1 return", "LEGION-2 return", "LEGION-3 return", "LEGION-4 agent_gone", "LEGION-6 restart",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the run_retros rows after timer removal = %q, want %q", got, want)
	}
	if _, err := st.pool.Exec(ctx, insertEndedRetro, "LEGION-7", "bound"); err == nil {
		t.Fatal("run_retros accepted bound after timer removal")
	}
}

func TestTheRunRetroReadsKeepEachNewEndCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	causes := map[string]record.RetroEndCause{"LEGION-1": record.RetroEndRestart, "LEGION-2": record.RetroEndMergeMoved}
	for issue, cause := range causes {
		if _, err := st.pool.Exec(ctx, insertEndedRetro, issue, string(cause)); err != nil {
			t.Fatalf("insert a row of %s ended by %s: %v", issue, cause, err)
		}
	}
	records := record.NewStore()
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		for issue, cause := range causes {
			run, err := records.RunRetro(ctx, tx, issue, 1)
			if err != nil {
				t.Errorf("read the run_retros row of %s ended by %s: %v", issue, cause, err)
				continue
			}
			newest, err := records.NewestRunRetro(ctx, tx, issue)
			if err != nil {
				t.Errorf("read the newest run_retros row of %s ended by %s: %v", issue, cause, err)
				continue
			}
			open, err := records.OpenRetroOfIssue(ctx, tx, issue)
			if err != nil {
				t.Errorf("read the open retro of %s ended by %s: %v", issue, cause, err)
				continue
			}
			if run == nil || run.EndedBy != cause || run.Outcome != record.RetroOutcomeStopped || run.Open() ||
				newest == nil || newest.EndedBy != cause || open != nil {
				t.Errorf("the reads of %s = run %+v, newest %+v, open %+v; want its row ended stopped by %s, and no open retro", issue, run, newest, open, cause)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
}
