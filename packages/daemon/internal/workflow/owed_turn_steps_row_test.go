package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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

// The silence reader matches the swept claim to its stored open run, then reads that task's
// scope and step row. Both tasks run implementer steps, under distinct numbered claims rather
// than their plan keys. For each sweep the other task's row is completed: picking its run or row
// loses the owed turn, while picking the role's own claim finds neither swept worker.
func TestASilenceReadsEachSweptWorkersOwnTaskAndStepRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	implA := walkSecondAgent(t, root.Key, claim.RoleImplementer)
	implB := agentClaim(t, root.Key, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber+1))
	runs := seedTwoImplementerTasks(t, pool, root, implA, implB, "work of a", "work of b")
	for _, want := range runs {
		t.Run(want.Ref.Place().Task, func(t *testing.T) {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), engine.store
				for _, run := range runs {
					place := run.Ref.Place()
					row := record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: run.Claim,
						StepTask: place.Task, StepPlace: place.Place, HandoffCommit: "head-" + place.Task}
					if run.Ref != want.Ref {
						row.CompletedAt = stepClock
					}
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				}
				read, err := engine.phaseWorkerRecord(ctx, tx, root.Key, root.Generation, claim.RoleImplementer, want.Claim)
				if err != nil || read == nil {
					t.Fatalf("the silence reading of %s = %+v (%v), want its own incomplete step", want.Claim, read, err)
				}
				place := want.Ref.Place()
				if read.scope.Task() != place.Task || read.scope.taskID != want.Ref.Task() ||
					read.scope.walk.Place.StepPlace(read.scope.Task()) != place || read.scope.run != want.Ref {
					t.Fatalf("the silence reading of %s selects scope %+v, want task %s at %+v on run %+v",
						want.Claim, read.scope, place.Task, place, want.Ref)
				}
				if read.entry.Ref != want.Ref || read.entry.Claim != want.Claim ||
					read.entry.Entry.Entry != want.Entry.Entry || read.entry.Entry.Task != want.Entry.Task {
					t.Fatalf("the silence reading of %s selects run %+v, want its stored run %+v", want.Claim, read.entry, want)
				}
				row, err := engine.phaseRowOn(ctx, tx, read.scope.issue, read.scope.walk, claim.RoleImplementer)
				if err != nil || row.StepTask != place.Task || row.StepPlace != place.Place ||
					row.HandoffCommit != "head-"+place.Task || !row.CompletedAt.IsZero() {
					t.Fatalf("the silence reading of %s selects row %+v (%v), want task %s's incomplete step %d",
						want.Claim, row, err, place.Task, place.Place)
				}
				for _, run := range runs {
					if run.Ref == want.Ref {
						continue
					}
					completed, err := engine.phaseWorkerRecord(ctx, tx, root.Key, root.Generation, claim.RoleImplementer, run.Claim)
					if err != nil || completed != nil {
						t.Fatalf("the silence reading of completed worker %s = %+v (%v), want no owed turn", run.Claim, completed, err)
					}
				}
				own := wakeTokenOf(t, root.Key, claim.RoleImplementer)
				if read, err := engine.phaseWorkerRecord(ctx, tx, root.Key, root.Generation, claim.RoleImplementer, own); err != nil || read != nil {
					t.Fatalf("the silence reading of unrelated role-own claim %s = %+v (%v), want none", own, read, err)
				}
				return nil
			})
		})
	}
}

// seedTwoImplementerTasks seeds on root a plan of two running tasks, each at a step of the
// implementer's role: a, `implementer:impl-a tester`, at its step 1, and b,
// `tester implementer:impl-b`, at its step 2, beside z, needing both and never started, the plan's
// one task that no task needs, as intake requires (record.HoldPlanSinks). It seeds an open run of
// each of those steps, under implA and implB, whose entries name the tasks entryA and entryB, b's
// started a minute after a's, and answers the two runs, a's first.
func seedTwoImplementerTasks(t *testing.T, pool *pgxpool.Pool, root record.Issue, implA, implB claim.Token, entryA, entryB string) []record.Run {
	t.Helper()
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer:impl-a", "tester"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "b", steps: []string{"tester", "implementer:impl-b"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	return []record.Run{
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
			implA, record.RunEntry{Entry: 1, Task: entryA}, stepClock, true),
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
			implB, record.RunEntry{Entry: 2, Task: entryB}, stepClock.Add(time.Minute), true),
	}
}
