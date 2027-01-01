package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func plannedRig(t *testing.T) (*rig, workflow.Handoff) {
	t.Helper()
	r := newRig(t, phase.Planning)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan", Given: "plan"})
	r.completed(record.PhaseRow{Role: claim.RolePlanner, Claim: "legion-legion-legion-208-planner", StepPlace: 1, HandoffCommit: "c1",
		Summary: "planned", HandoffRecord: "rec-plan", HandoffVersion: 1, HandoffReport: planBody, HandoffSession: "ses-planner"})
	return r, workflow.Handoff{Word: "plan", Version: 1, Role: "planner", Session: "ses-planner", Head: "c1", Summary: "planned", Body: planBody}
}

func TestAMoveEntersThePlaceTheCoreChose(t *testing.T) {
	t.Parallel()
	r, planned := plannedRig(t)
	tester := r.load(workflow.Event{}).Tasks[0].Line[2].Claim
	owe := workflow.Owe{Claim: tester, Role: "tester", Task: "default", Place: 3, Phase: workflow.Testing, Entry: 1, Report: planned}
	r.carry("jump", func(s *workflow.State) { s.Tasks[0].At = 3 },
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}})
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != 3 || task.State != workflow.TaskRunning {
		t.Errorf("the task stands at place %d, %s; want place 3, running", task.At, task.State)
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Phase != phase.Testing {
		t.Errorf("the outbox holds the starts %+v, want the tester's at testing", starts)
	}
	if n := r.count(`select count(*) from issues where key = $1 and phase = 'testing' and status = 'in_progress'`, issueKey); n != 1 {
		t.Errorf("issues standing at testing with its status in_progress = %d, want 1: the daemon writes no display stage", n)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'planner' and run = 'ended' and end_commit = 'c1'`, issueKey); n != 1 {
		t.Errorf("the planner's runs ended at c1 = %d, want the core's end", n)
	}
}

func TestARowOfNoStepStandsForItsRolesSteps(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing)
	approved := &record.ReviewDecision{State: workflow.DecisionApproved, Head: "h4", Body: "ship it"}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer,
			Claim: "legion-legion-legion-208-reviewer", Decision: approved})
	})
	row, ok := rowOf(r.load(workflow.Event{}), "reviewer")
	if !ok || row.Task != "default" || row.Place != 4 || !reflect.DeepEqual(row.Decision, workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h4", Body: "ship it"}) {
		t.Fatalf("the reviewer's row loads as %+v (found %v), want the approval at place 4 of task default", row, ok)
	}
}

func TestARunOffItsTasksLineKeepsItsRecordedPhase(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set attempt.place = 9 where issue = $1 and role = 'tester'`, issueKey)
		return err
	})
	var found []workflow.Run
	for _, run := range r.load(workflow.Event{}).Runs {
		if run.Role == "tester" {
			found = append(found, run)
		}
	}
	if len(found) != 1 || found[0].Place != 0 || found[0].Phase != workflow.Testing || found[0].Entry != 1 {
		t.Fatalf("the tester's runs load as %+v, want its run of entry 1 at place 0, recorded at testing", found)
	}
}
