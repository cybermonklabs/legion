package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The silence repairs weigh whether a worker is owed a turn on the row of its standing step
// (record.StepRowOf), not another place of the same role. Task a's tester stands at planned step
// 2, whose row holds no completion, beside completed rows of steps 1 and 3. Those completions do
// not clear the standing step's owed turn. The planned reviewer step has no row, so its empty
// step row still owes a turn. A worker with no open run uses its role's own claim (StepWorker).
// Making StepRowOf return the first row of the role instead of matching the step is the control.
func TestThePhaseWorkerOwedTurnIsReadOffItsStepsRow(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	done := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	rows := []record.PhaseRow{
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 1, CompletedAt: done},
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 2},
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 3, CompletedAt: done},
	}
	for _, tc := range []struct {
		at       phase.Phase
		role     claim.Role
		position int
		// want is the row the worker is weighed on, given the step it works.
		want func(step record.RunningStep) record.PhaseRow
	}{
		{phase.Testing, claim.RoleTester, 2, func(record.RunningStep) record.PhaseRow { return rows[1] }},
		{phase.Reviewing, claim.RoleReviewer, 4, func(step record.RunningStep) record.PhaseRow {
			return record.PhaseRow{Role: claim.RoleReviewer, StepTask: step.Task, StepPlace: step.Place.Position}
		}},
	} {
		issue := record.Issue{Key: key, Project: "LEGION", Phase: tc.at, Generation: 1}
		issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, true,
			[]pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: tc.position, Role: string(tc.role), Agent: string(tc.role), At: tc.position}})
		step, open := openStepIn(OpenStepsOf(issue), tc.role)
		if !open {
			t.Fatalf("the open steps of %s in %s = %+v; want the %s's", key, tc.at, OpenStepsOf(issue), tc.role)
		}
		own, err := claim.NewToken("legion", key, tc.role)
		if err != nil {
			t.Fatal(err)
		}
		if worker, err := StepWorker("legion", key, step, nil); err != nil || worker != own {
			t.Fatalf("the worker of the %s's step = %s, %v; want its own claim %s, no run of the step being open", tc.role, worker, err, own)
		}
		row, _ := record.StepRowOf(rows, step.Role, step.Task, step.Place.Position)
		owed, err := PhaseWorkerOwedTurn(context.Background(), nil, ghrepo.Renames{}, nil, issue, step.Phase, row)
		if want := tc.want(step); err != nil || !owed || !reflect.DeepEqual(row, want) {
			t.Fatalf("the %s's step's row = %+v, owed %t (%v); want %+v, owed its turn", tc.role, row, owed, err, want)
		}
	}
}

// A merger's terminating fact is read at its task's merging phase, even while another task keeps
// the aggregate issue at implementing. Another task's merged pull request finishes no merge, and
// the merging task's own merged pull request finishes no implementing step.
func TestAWorkersOwedTurnReadsItsTasksPhaseWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
		task := storedTaskID(t, tx, m.engine.store, child.Key, child.Generation, "a")
		at := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if err := m.engine.store.MoveTask(ctx, tx, task, at, record.TaskRunning); err != nil {
			return err
		}
		started := stepClock
		if _, err := m.engine.store.StartRun(ctx, tx, task, at, record.RunStart{
			Claim: wakeTokenOf(t, child.Key, claim.RoleImplementer), StartedAt: started,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: 1, Kind: record.PlaceStep, Generation: child.Generation, StartedAt: &started}
			}}); err != nil {
			return err
		}
		return m.engine.WriteIssue(ctx, tx, child)
	})
	for _, merged := range []bool{false, true} {
		if merged {
			m.merge(t)
		}
		m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
			if child.Phase != phase.Implementing {
				t.Fatalf("premise: the mixed-phase issue stands in %s, want implementing", child.Phase)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleMerger} {
				step, open := readyStep(child, role)
				if !open {
					t.Fatalf("the mixed-phase issue has no running %s step: %+v", role, child.Running)
				}
				scope, err := m.engine.ScopeOfStep(ctx, tx, child, step)
				if err != nil {
					return err
				}
				row, err := m.engine.phaseRowOn(ctx, tx, child, scope.walk, role)
				if err != nil {
					return err
				}
				owed, err := PhaseWorkerOwedTurn(ctx, m.engine.store, m.engine.cfg.RepositoryRenames, tx, child, step.Phase, row)
				if err != nil {
					return err
				}
				want := role != claim.RoleMerger || !merged
				if owed != want {
					t.Fatalf("the %s of task %s at %s is owed a turn %t with b's pull request merged %t, want %t",
						role, step.Task, step.Phase, owed, merged, want)
				}
			}
			return nil
		})
	}
}
