package record_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestPlanTaskReadsRunRequiresItsStoredIdentityPlaceAndEntry(t *testing.T) {
	t.Parallel()
	st, records := migratedStore(t), NewStore()
	var current PlanTask
	var runs [6]Run
	inTx(t, st, func(tx pgx.Tx) {
		for _, at := range []struct {
			issue      string
			generation uint64
		}{{"LEGION-208", 2}, {"LEGION-208", 1}, {"LEGION-209", 2}} {
			owner, err := claim.NewToken("legion", at.issue, claim.RoleArchitect)
			must(t, err)
			v, tasks, steps := ownersPlan(at.issue, at.generation, 1, owner, planGivenAt)
			tasks = append(tasks, PlanTask{Issue: at.issue, Generation: at.generation, Task: "b", PlanVersion: 1,
				BlockText: "Build another widget.", State: TaskWaiting})
			steps = append(steps,
				PlanStep{Issue: at.issue, Generation: at.generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: at.issue, Generation: at.generation, Task: "b", Position: 2, Role: "reviewer", Type: "review"})
			if at.issue == "LEGION-208" && at.generation == 2 {
				tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
			}
			seedPlan(t, tx, v, tasks, steps)
		}
		for i, at := range []struct {
			issue      string
			generation uint64
			task       string
			place      TaskPlace
		}{
			{"LEGION-208", 2, "a", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-208", 2, "b", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-208", 1, "a", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-209", 2, "a", TaskPlace{Kind: PlaceStep, Position: 2}},
			{"LEGION-208", 2, "a", TaskPlace{Kind: PlaceStep, Position: 1}},
			{"LEGION-208", 2, "a", TaskPlace{Kind: PlaceMerge}},
		} {
			id := taskOf(t, tx, at.issue, at.generation, at.task).ID
			if i == 0 {
				current = taskOf(t, tx, at.issue, at.generation, at.task)
			}
			token, err := claim.NewToken("legion", at.issue, claim.RoleImplementer)
			must(t, err)
			begin := runStart(at.place.StepPlace(at.task), token, planGivenAt)
			begin.Entry = RunEntry{Entry: 7, Task: "Read the implementation."}
			run, err := records.StartRun(t.Context(), tx, id, at.place, begin)
			must(t, err)
			runs[i] = run
			end(t, tx, run.Ref)
		}
	})
	valid := runs[0]
	zeroRef, zeroID := valid, current
	zeroRef.Ref, zeroID.ID = StepRef{}, TaskID{}
	for _, tc := range []struct {
		name     string
		task     PlanTask
		run      Run
		position int
		entry    int64
		want     bool
	}{
		{"current run", current, valid, 2, 7, true},
		{"zero reference", current, zeroRef, 2, 7, false},
		{"zero task identity", zeroID, valid, 2, 7, false},
		{"zero reference and identity", zeroID, zeroRef, 2, 7, false},
		{"zero task and run", PlanTask{}, Run{}, 0, 0, false},
		{"another task", current, runs[1], 2, 7, false},
		{"earlier generation", current, runs[2], 2, 7, false},
		{"another issue", current, runs[3], 2, 7, false},
		{"another actual position", current, runs[4], 2, 7, false},
		{"another actual kind", current, runs[5], 2, 7, false},
		{"another payload position", current, valid, 1, 7, false},
		{"another payload entry", current, valid, 2, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.task.ReadsRun(tc.run, tc.position, tc.entry); got != tc.want {
				t.Fatalf("ReadsRun = %t, want %t for task %+v, run %+v, position %d and entry %d",
					got, tc.want, tc.task, tc.run, tc.position, tc.entry)
			}
		})
	}
}
