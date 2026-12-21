package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The core must see both the plan's logical agent and the actual claim agent.
// A name reserved for another role cannot make two steps appear unrelated.
func TestLoadReadsBothRunningAgentIdentities(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set agent = 'reviewer' where issue = $1 and generation = 7 and task = 'default' and position = 2`, issueKey)
		return err
	})
	s := r.load(workflow.Event{})
	step := s.Tasks[0].Line[1]
	if step.Agent != "reviewer" || step.ClaimAgent != "implementer" {
		t.Errorf("the implementation step names agents %q and %q, want reviewer and implementer", step.Agent, step.ClaimAgent)
	}
	if !s.RunningAgentsKnown {
		t.Fatal("the record's running-agent snapshot is not marked authoritative")
	}
	if len(s.RunningAgents) != 1 || s.RunningAgents[0].Task != "default" || s.RunningAgents[0].Agent != "reviewer" ||
		s.RunningAgents[0].ClaimAgent != "implementer" || s.Tasks[0].State != workflow.TaskRunning {
		t.Fatalf("running agents = %+v, want the unheld default task with reviewer/implementer identities", s.RunningAgents)
	}
}

func TestLoadOmitsPlannedStepsWaitingForAgentFromRunningSnapshot(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	before := r.load(workflow.Event{})
	if !before.RunningAgentsKnown || len(before.RunningAgents) != 1 ||
		before.RunningAgents[0].Task != "default" || before.RunningAgents[0].Place != 2 {
		t.Fatalf("before the wait, want an authoritative snapshot with default/2: %+v", before.RunningAgents)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update plan_tasks set step_wait = $1
			where issue = $2 and generation = 7 and task = 'default' and state = 'running' and position = 2`,
			workflow.WaitAgent, issueKey)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("set one current step wait, affected %d rows", tag.RowsAffected())
		}
		return nil
	})
	after := r.load(workflow.Event{})
	if len(after.Tasks) != 1 || after.Tasks[0].ID != "default" || after.Tasks[0].At != 2 ||
		after.Tasks[0].State != workflow.TaskRunning || after.Tasks[0].Wait != workflow.WaitAgent {
		t.Fatalf("wanted the same current planned step with its agent wait: %+v", after.Tasks)
	}
	if !after.RunningAgentsKnown || len(after.RunningAgents) != 0 {
		t.Fatalf("a waiting planned step must not occupy an agent: %+v", after.RunningAgents)
	}
}
