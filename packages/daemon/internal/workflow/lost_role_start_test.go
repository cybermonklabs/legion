package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A role the deployment no longer defines, or a model it no longer lists that a role of the plan
// runs on, stops no task (design row 3, dispatch://INFRA-3570/artifact/design-2026-12-15-md): the
// move into a step of that role starts it as every move does, the claim then fails to start for
// that reason (the daemon's spawn refuses it, supervise.CauseLaunchRefused), and its failure holds
// the task as a failed claim's does and tells the controller, naming the issue, the task, the step
// and the role or the model the deployment lost.
//
// The fault it catches is a lost role that stops its task, or starts nothing, so that no agent and
// no person is told the step cannot start (its control: the move's start into a lost step left
// out, under which no start of the role is queued).
func TestAStepWhoseRoleOrModelTheDeploymentLostStartsAndItsFailureTellsTheController(t *testing.T) {
	t.Parallel()
	t.Run("a role the deployment no longer defines", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		delete(engine.cfg.Deployment.Roles, "checker")
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "implementer", "checker")

		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 {
			t.Fatalf("the move into the checker's step queued the starts %+v, want one", starts)
		}
		lostRoleFails(t, pool, engine, root.Key, "checker", stepPlace(2),
			"step 2 names the role checker, which the deployment no longer defines")
	})

	t.Run("a model the deployment no longer lists", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		planProbedOnModel(t, pool, listingModels("m-a", "m-b"), root, "m-b", "prober", "implementer")
		after := listingModels("m-a")

		move(t, pool, after, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

		if starts := roleStartsOf(t, pool, root.Key, "prober"); len(starts) != 1 {
			t.Fatalf("the gate's opening queued the prober's starts %+v, want one", starts)
		}
		lostRoleFails(t, pool, after, root.Key, "prober", stepPlace(1),
			"step 1 names the role prober, whose model m-b the deployment no longer lists")
	})
}

// lostRoleFails applies the failure of role's claim on key, which the daemon's spawn refused for
// the role or the model the deployment lost, and fails unless task a stands held at place and the
// controller is told once, in a notice that names key, task a and why.
func lostRoleFails(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role string, place record.TaskPlace, why string) {
	t.Helper()
	failed := intake.ClaimFailed{Issue: key, Role: claim.Role(role), Cause: supervise.CauseLaunchRefused,
		Reason: "launch refused, charged no launch failure: the role of the claim is lost"}
	if _, err := intake.ApplyFact(context.Background(), pool, "supervise", role+"-failed", failed, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the failure of the %s's claim: %v", role, err)
	}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskHeld || task.Place != place {
		t.Fatalf("task a after the %s's failed start is %s at %+v, want held at %+v", role, task.State, task.Place, place)
	}
	reasons := outboxStrings(t, pool, `select payload->>'reason' from outbox where kind = 'controller_notice' and issue = $1 order by id`, key)
	if len(reasons) != 1 || !strings.Contains(reasons[0], key) || !strings.Contains(reasons[0], "task a") || !strings.Contains(reasons[0], why) {
		t.Fatalf("the controller notices of %s = %q, want one naming %s, task a and %q", key, reasons, key, why)
	}
}
