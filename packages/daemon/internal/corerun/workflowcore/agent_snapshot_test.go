package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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
		s.RunningAgents[0].ClaimAgent != "implementer" || s.RunningAgents[0].ChildrenHeld {
		t.Fatalf("running agents = %+v, want the unheld default task with reviewer/implementer identities", s.RunningAgents)
	}
}

// putOwnerTesterPlan writes version 1 of the plan of the issue's generation 7: the one task
// default, waiting at no act, whose steps are the implementer and the tester under the key owner
// (`implementer tester:owner`), each of its role's type (plan.BuiltinRoles).
func putOwnerTesterPlan(ctx context.Context, tx pgx.Tx) error {
	records, roles := record.NewStore(), plan.BuiltinRoles()
	version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
	task := record.PlanTask{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, PlanVersion: 1, BlockText: "Do the work.",
		State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, Position: 1, Role: "implementer", Type: roles["implementer"].Type},
		{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, Position: 2, Role: "tester", Type: roles["tester"].Type, AgentKey: "owner"},
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
}

// A step of the key owner names no agent of the issue (record.PlaceAgent), so the record's running
// step names none (record.RunningStep.Agent and RunsAsAgent are empty, which the control reads):
// the occupant the core loads carries the step's claim, the issue's own architect's, as its claim
// agent, as a waiter of that step carries it, so the core reads the owner busy while it works it.
func TestLoadReadsTheOwnersRunningStepUnderItsClaim(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	var running []record.RunningStep
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putOwnerTesterPlan(ctx, tx); err != nil {
			return err
		}
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		seeded, err := recordtest.SeedAt(ctx, tx, records, *issue, phase.Testing)
		if err != nil {
			return err
		}
		running, err = records.RunningSteps(ctx, tx, seeded, record.PhaseCopy{Phase: seeded.Phase, Hold: seeded.Hold})
		return err
	})
	if len(running) != 1 || running[0].Agent != "" || running[0].RunsAsAgent != "" {
		t.Fatalf("the record reads the running steps %+v, want the owner's one step naming no agent: this case proves nothing", running)
	}
	own, err := record.OwnerClaim(record.Issue{Key: issueKey, Project: "LEGION"})
	if err != nil {
		t.Fatal(err)
	}
	s := r.load(workflow.Event{})
	if step := s.Tasks[0].Line[1]; !step.Owner || step.Claim != string(own) || s.Tasks[0].At != 2 {
		t.Fatalf("the task stands at %d on the line %+v, want it at the owner's step on %s: this case proves nothing", s.Tasks[0].At, s.Tasks[0].Line, own)
	}
	want := workflow.AgentOccupant{Task: plan.DefaultTask, Place: 2, ClaimAgent: string(own)}
	if !s.RunningAgentsKnown || len(s.RunningAgents) != 1 || s.RunningAgents[0] != want {
		t.Fatalf("running agents = %+v, want %+v", s.RunningAgents, want)
	}
}
