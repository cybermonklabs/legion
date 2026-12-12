package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The projection identifies the open run, not the claim's role before its step's re-role.
func TestAPhaseReminderOfAKeyedClaimHoldsTheStepOfAnotherRoleInAPlanOfOneTask(t *testing.T) {
	t.Parallel()
	const keyed = claim.Token("legion-legion-legion-209-implementer")
	const own = claim.Token("legion-legion-legion-209-tester")
	for _, keyedStep := range []bool{true, false} {
		agent, worker := "tester", own
		if keyedStep {
			agent, worker = "implementer", keyed
		}
		view := pods.IdleView{Issue: "LEGION-209", Project: "legion", Generation: 3,
			StepStanding: pods.StepStanding{Phase: phase.Testing, Planned: true,
				Running: []pods.RunningRow{{Task: "a", Kind: "step", Position: 2, Role: "tester", Agent: agent, At: 2}}}}
		for _, token := range []claim.Token{keyed, own} {
			c := pods.IdleClaim{Token: token, Role: claim.RoleTester, ServingGeneration: 3}
			if token == keyed {
				c.Role = claim.RoleImplementer
			}
			if token == worker {
				c.WorkTask, c.WorkRole, c.WorkPhase = "a", claim.RoleTester, phase.Testing
			}
			if got := idlePhaseOpen(view, IdleOpenSteps(view), c); got != (token == worker) {
				t.Errorf("keyed step %t, claim %s: idlePhaseOpen = %t, want %t", keyedStep, token, got, token == worker)
			}
		}
	}
}

// A keyed step's stored run names its key's claim even while that claim holds its earlier role.
// The canonical tester claim works nothing there; an unkeyed tester step reverses that choice.
func TestAKeyedClaimWorksTheStepOfAnotherRoleInAPlanOfOneTask(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{true, false} {
		pool := migratedPool(t)
		const key = "LEGION-209"
		seedSessionIssue(t, pool, key, phase.Testing)
		steps := []string{"implementer", "tester", "reviewer"}
		worker := agentClaim(t, key, "tester")
		if keyed {
			steps = []string{"implementer:a", "tester:a", "reviewer"}
			worker = agentClaim(t, key, "implementer")
		}
		seedSessionPlan(t, pool, key, phase.Testing, steps...)
		engine := returnEngine()
		issue := issueOf(t, pool, engine, key)
		var runs []record.Run
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			runs, err = engine.store.OpenRuns(context.Background(), tx, []string{key})
			return err
		})
		if len(issue.Running) != 1 || len(runs) != 1 || runs[0].Claim != worker {
			t.Fatalf("keyed %t: running %+v, runs %+v, want one tester run on %s", keyed, issue.Running, runs, worker)
		}
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			c := supervise.Claim{Token: agentClaim(t, key, claim.Agent(role)), Project: "legion", Issue: key, Role: role}
			if got := isStepWorker(c, issue, issue.Running[0], runs); got != (c.Token == worker) {
				t.Errorf("keyed %t: isStepWorker(%s) = %t, want %t", keyed, c.Token, got, c.Token == worker)
			}
		}
	}
}

// A fact from a claim still holding implementer belongs to its tester run, not to a sibling
// task whose open run happens to work the implementer's role.
func TestAKeyedClaimsTaskIsItsOpenRunsTaskAcrossRoles(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-209"
	seedSessionIssue(t, pool, key, phase.Testing)
	seedTasks(t, pool, key, 1,
		planTask{id: "a", steps: []string{"implementer:a", "tester:a"}, agents: []claim.Agent{"implementer", "implementer"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
			state: record.TaskRunning, place: stepPlace(1)})
	a, b := agentClaim(t, key, "implementer"), agentClaim(t, key, "implementer-2")
	seedRunAt(t, pool, key, 1, stepPlace(2).StepPlace("a"), a, record.RunEntry{}, stepClock, true)
	seedRunAt(t, pool, key, 1, stepPlace(1).StepPlace("b"), b, record.RunEntry{}, stepClock, true)
	engine := returnEngine()
	issue := issueOf(t, pool, engine, key)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for token, want := range map[claim.Token]string{a: "a", b: "b"} {
			scope, err := engine.scopeOfRole(t.Context(), tx, issue, claim.RoleImplementer, token)
			if err != nil {
				return err
			}
			if scope.walk.Task != want {
				t.Errorf("the claim %s's fact reached task %s, want its own run's %s", token, scope.walk.Task, want)
			}
		}
		return nil
	})
}
