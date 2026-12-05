package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A keyed agent works every step of its key in one claim, whatever the step's role: here the key's
// agent, named tester, works task a's tester step and task b's reviewer step, and its claim is the
// tester's. With task a at its implementer's step and task b at its reviewer's, that claim runs the
// reviewer's step, so its completion is of that step's role (completionPosition.stepRole): it is
// judged by the reviewer's rules — no verdict, which the tester's rule would require — on task b's
// reviewing, and the fact carries the reviewer's role and task b.
//
// The fault it catches is the completion judged as the role the claim was made for (its control:
// stepRole's `if p.agentRole != "" {` read as `if false {`, under which the reviewer's completion
// with no verdict is refused 400 TESTER_VERDICT_REQUIRED, and with one, 409
// HANDOFF_NOT_CURRENT_PHASE).
func TestAKeyedClaimCompletesTheStepOfItsOtherRoleAsThatRole(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-212"
	seedIssueAt(t, h, key, phase.Implementing)
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing", AgentKey: "k", Agent: "tester"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", AgentKey: "k", Agent: "tester"},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, at := range []struct {
			task  string
			place int
		}{{"a", 1}, {"b", 2}} {
			if err := records.MoveTask(ctx, tx, key, 1, at.task, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}

	keyed := newLiveClaim(t, h, key, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: keyed.grant(t), Summary: "reviewed",
		HandoffID: keyed.writeHandoff("review", 1), HandoffVersion: 1}))
	applied := facts.recorded()
	fact, ok := applied[len(applied)-1].(intake.HandoffComplete)
	if !ok || fact.Role != claim.RoleReviewer || fact.Task != "b" {
		t.Fatalf("the keyed claim's completion applied %#v, want the reviewer's completion of task b", applied[len(applied)-1])
	}
}
