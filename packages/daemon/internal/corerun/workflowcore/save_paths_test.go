package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move whose step waits for its task's join is Save's to write, before the join's wait: a task
// waiting for its needs that the step starts at its next place with its join pending stands running
// there, waiting for the join, and the join is queued.
func TestAMoveIntoAStepThatWaitsForItsJoinIsSavesToWrite(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'waiting' where issue = $1`, issueKey)
		return err
	})
	r.carry("join", func(s *workflow.State) {
		s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].Wait, s.Tasks[0].JoinAttempt = 2, workflow.TaskRunning, workflow.WaitJoin, s.Tasks[0].JoinAttempt+1
	}, workflow.Effect{Kind: workflow.EffectJoin, Join: workflow.Join{Task: "default", Attempt: 1, Role: "implementer", Place: 2,
		Phase: workflow.Implementing, From: workflow.Planning}})
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'running' and step_wait = 'join'`, issueKey); n != 1 {
		t.Fatalf("tasks running and waiting for their join = %d, want 1", n)
	}
}

// A report whose row names no commit and no handoff record, as the pass of a step of the type
// implementation before the implementer is, is a completed row all the same: the step it owes
// starts on it.
func TestAReportOfNoCommitAndNoRecordStartsTheNextStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 1, Task: "plan", Given: "plan"})
	r.completed(record.PhaseRow{Role: claim.RolePlanner, Claim: "legion-legion-legion-208-planner", StepPlace: 1, Summary: "planned",
		HandoffVersion: 1, Verdict: workflow.VerdictPass})
	implementer := r.load(workflow.NewRestart(0)).Tasks[0].Line[1].Claim
	owe := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Entry: 1,
		Report: workflow.Handoff{Version: 1, Role: "planner", Verdict: workflow.VerdictPass, Summary: "planned"}}
	r.carry("move", func(s *workflow.State) { s.Tasks[0].At = 2 },
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: owe}, opens(owe),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed}})
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("the outbox holds the starts %+v, want the implementer's", starts)
	}
}
