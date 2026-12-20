package workflowcore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// Today's behaviour, held for INFRA-6532's progress proof: a task a later version adds back under the
// id of a task an earlier version removed loads the removed task's runs. A proof premise that a task
// a version adds has no loaded run at its first place does not hold of this state; a change of the
// loader or of the removal that drops such runs changes this test with it. A run row (step_starts)
// names its task by its issue, generation and id, with no foreign key to plan_tasks, and a version's
// removal (record.Store.DeleteTasks) deletes the plan_tasks row alone. The loader reads the runs of
// the issue's own generation under the plan task of their id (Core.runs: the latest run of each
// entry, record.Store.EntryRuns, any mark; runOf, load.go:649-656): while the id is out of the plan no
// run of it is read, and once a version gives the id again its old run is read with it. The open runs
// are another field (State.OpenRuns, record.Store.OpenRuns, run = 'open'), which holds none of it,
// since the stop ended the run.
//
// Task b of generation 7 runs its first step (a run of entry 1), its owner stops it and the run
// ends, version 2 removes b and version 3 gives it again, waiting for a. The store holds b's ended
// run row, and the loaded state holds b unstarted (running at no place, waiting for nothing) beside
// that run, with no open run of b.
func TestATaskAVersionAddsBackLoadsTheRunsOfTheTaskItRemoved(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	const generation = 7
	at := epoch.Add(-time.Hour)
	planOf := func(version int, ids ...string) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
		v := record.PlanVersion{Issue: issueKey, Generation: generation, Version: version, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: at.Add(time.Duration(version) * time.Minute)}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range ids {
			task := record.PlanTask{Issue: issueKey, Generation: generation, Task: id, PlanVersion: version, BlockText: "Do " + id + ".", State: record.TaskWaiting}
			step := record.PlanStep{Issue: issueKey, Generation: generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"}
			if id == "b" {
				task.Needs = []string{"a"}
				step.Role, step.Type = "reviewer", "review"
			}
			tasks, steps = append(tasks, task), append(steps, step)
		}
		return v, tasks, steps
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePlan(ctx, tx, issueKey, generation); err != nil {
			return err
		}
		v1, tasks1, steps1 := planOf(1, "a", "b")
		if err := records.PutPlan(ctx, tx, v1, tasks1, steps1); err != nil {
			return err
		}
		b, err := recordtest.TaskOf(ctx, tx, records, issueKey, generation, "b")
		if err != nil {
			return err
		}
		first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if err := records.MoveTask(ctx, tx, b, first, record.TaskRunning); err != nil {
			return err
		}
		run, err := records.StartRun(ctx, tx, b, first, record.RunStart{Claim: "legion-legion-legion-208-reviewer", StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "Review b."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "b", Step: 1, Kind: record.PlaceStep, Role: "reviewer", Generation: generation, StartedAt: &at}
			}})
		if err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, b, "task b of LEGION-208 was stopped by its owner"); err != nil {
			return err
		}
		if _, ended, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil || !ended {
			return fmt.Errorf("end b's run %+v: ended %t, %v", run.Ref, ended, err)
		}
		if err := records.DeleteTasks(ctx, tx, issueKey, generation, []string{"b"}); err != nil {
			return err
		}
		v2, tasks2, steps2 := planOf(2, "a")
		if err := records.PutPlan(ctx, tx, v2, tasks2, steps2); err != nil {
			return err
		}
		v3, tasks3, steps3 := planOf(3, "a", "b")
		return records.PutPlan(ctx, tx, v3, tasks3, steps3)
	})
	rows := r.count(`select count(*) from step_starts where issue = $1 and generation = $2 and task = 'b' and run = 'ended'`, issueKey, generation)
	state := r.load(workflow.Event{})
	var b *workflow.Task
	for i := range state.Tasks {
		if state.Tasks[i].ID == "b" {
			b = &state.Tasks[i]
		}
	}
	var runs []workflow.Run
	for _, run := range state.Runs {
		if run.Task == "b" {
			runs = append(runs, run)
		}
	}
	var open []workflow.OpenRun
	for _, run := range state.OpenRuns {
		if run.Task == "b" {
			open = append(open, run)
		}
	}
	t.Logf("after version 3 gave b again: ended run rows of b %d; loaded b %+v; loaded runs of b %+v; open runs of b %+v", rows, b, runs, open)
	if b == nil || b.State != workflow.TaskRunning || b.At != 0 || b.Wait != "" {
		t.Fatalf("setup: the loaded state holds b as %+v; want it read unstarted: running at no place, waiting for nothing", b)
	}
	if rows != 1 || len(runs) != 1 || runs[0].Entry != 1 || runs[0].Place != 1 {
		t.Errorf("today's behaviour: b given again has %d ended run rows and the loaded runs %+v; want the removed b's one run, entry 1 at place 1, in both", rows, runs)
	}
	if len(open) != 0 {
		t.Errorf("b given again has the open runs %+v; want none: the stop ended the run", open)
	}
}
