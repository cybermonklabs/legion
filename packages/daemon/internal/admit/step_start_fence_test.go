package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// linter is a second role the issue's plan defines, which runs as the phase step as checker does.
const linter claim.Role = "linter"

// Custom roles share phase.Step, so phase and generation alone cannot distinguish their starts.
// The queued linter start must end when its run ends on a return to the checker.
func TestAnOwedStartOfAnotherStepsRoleIsEnded(t *testing.T) {
	t.Parallel()
	const key = "LEGION-101"
	for _, tc := range []struct {
		name string
		at   int
		kept bool
	}{
		{"the linter's start with the task at the checker's step 2", 2, false},
		{"the control: the linter's start with the task at its step 3", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			seedSlotted(t, pool, "LEGION-100", "A")
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := context.Background(), record.NewStore()
				architect, err := claim.NewToken(project, key, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: fixedNow}
				task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
					{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(checker), Type: "testing"},
					{Issue: key, Generation: 1, Task: "a", Position: 3, Role: string(linter), Type: "testing"},
				}
				if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
					t.Fatalf("seed the plan of %s: %v", key, err)
				}
			})
			capMember(t, pool, "LEGION-100", key, phase.Step, "in_progress", "A1")
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := context.Background(), record.NewStore()
				task := storedTaskID(t, tx, records, key, 1, "a")
				moveTo := func(position int, role claim.Role, entry int64) {
					t.Helper()
					open, err := records.OpenRuns(ctx, tx, []string{key})
					if err != nil {
						t.Fatal(err)
					}
					for _, run := range open {
						if run.Ref.Task() == task {
							if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
								t.Fatal(err)
							}
						}
					}
					place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
					if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
						t.Fatalf("seed the task of %s at step %d: %v", key, position, err)
					}
					token, err := claim.NewToken(project, key, role)
					if err != nil {
						t.Fatal(err)
					}
					startStepRun(t, tx, records, key, 1, "a", place, token, record.RunEntry{Entry: entry}, fixedNow)
				}
				moveTo(3, linter, 1)
				if err := workflow.StartOrOwe(ctx, tx, records, key, record.SuperviseRequest{Op: "start", Tree: "LEGION-100", Role: linter,
					Generation: 1, Phase: phase.Step, PlanTask: "a", Task: "Lint " + key + ".", Entry: 1}, fixedNow); err != nil {
					t.Fatalf("owe %s the linter's start: %v", key, err)
				}
				if tc.at == 2 {
					moveTo(2, checker, 0)
				}
			})
			if owed := owedStarts(t, pool, key); len(owed) != 1 || owed[0].role != linter {
				t.Fatalf("the starts %s owes before the pass = %#v, want the linter's", key, owed)
			}

			tick(t, pool, admission, "tick")

			linters := 0
			for _, start := range startsOf(t, pool, key) {
				if start.role == linter {
					linters++
				}
			}
			if kept := linters == 1; kept != tc.kept || linters > 1 {
				t.Fatalf("the linter's starts of %s after the pass, with the task at step %d: %d (%#v), want kept %t",
					key, tc.at, linters, startsOf(t, pool, key), tc.kept)
			}
		})
	}
}
