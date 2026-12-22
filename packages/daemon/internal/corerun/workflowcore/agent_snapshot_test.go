package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The line and the running snapshot keep the same named slot when its role changes.
func TestLoadKeepsTheNamedSlotAcrossRoles(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update plan_steps set agent = 'reviewer' where issue = $1 and generation = 7 and task = 'default' and position = 2`, issueKey)
		return err
	})
	s := r.load(workflow.Event{})
	step := s.Tasks[0].Line[1]
	if step.Role != workflow.Implementer || step.Agent != "reviewer" || step.ClaimAgent != "reviewer" {
		t.Errorf("the implementation step = %+v, want the implementer role on the reviewer slot", step)
	}
	if !s.RunningAgentsKnown {
		t.Fatal("the record's running-agent snapshot is not marked authoritative")
	}
	if len(s.RunningAgents) != 1 || s.RunningAgents[0].Task != "default" || s.RunningAgents[0].Agent != "reviewer" ||
		s.RunningAgents[0].ClaimAgent != "reviewer" || s.RunningAgents[0].ChildrenHeld {
		t.Fatalf("running agents = %+v, want the unheld default task on the reviewer slot", s.RunningAgents)
	}
}
