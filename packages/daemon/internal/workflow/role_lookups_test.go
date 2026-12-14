package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoImplementers seeds LEGION-208 with tasks a and b, each at its implementer step, each worked by
// an agent of its own: b's run started first, on impl-b's claim, and a's after it, on impl-a's.
// The store reads the open runs by task, so a reader that takes the first open run of the
// implementer reads a's run whatever task it means. It answers the issue and the two claims.
func twoImplementers(t *testing.T, pool *pgxpool.Pool) (record.Issue, claim.Token, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	running := func(id string, agents []claim.Agent) planTask {
		return planTask{id: id, steps: []string{"implementer", "reviewer"}, agents: agents, state: record.TaskRunning, place: stepPlace(1)}
	}
	seedTasks(t, pool, root.Key, root.Generation, running("a", []claim.Agent{"impl-a", "reviewer-a"}), running("b", []claim.Agent{"impl-b", "reviewer-b"}))
	implA, implB := agentClaim(t, root.Key, "impl-a"), agentClaim(t, root.Key, "impl-b")
	at := stepClock.Add(time.Hour)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		implB, record.RunEntry{Entry: 1}, at.Add(-2*time.Minute), true)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		implA, record.RunEntry{Entry: 2}, at.Add(-time.Minute), true)
	return root, implA, implB
}

// A reader that names a role and no task gets no worker where two tasks' runs of that role run on
// two claims: RoleWorker refuses, naming both, rather than answer the first task's agent.
func TestRoleWorkerRefusesARoleThatTwoTasksWorkOnTwoClaims(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, implA, implB := twoImplementers(t, pool)
	var worker claim.Token
	var err error
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		worker, err = roleWorkerIn(ctx, engine.store, tx, root, claim.RoleImplementer)
		return nil
	})
	if err == nil {
		t.Fatalf("RoleWorker of the implementer of %s = %q with no error, want a refusal: tasks a and b run the implementer on %s and %s", root.Key, worker, implA, implB)
	}
}

// A request for every claim of an issue reaches each worker of a role, so where two tasks run the
// implementer on two claims that no stored claim names yet, both are reached, not only the first.
func TestEveryClaimReachesEachWorkerOfARoleThatTwoTasksWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, implA, implB := twoImplementers(t, pool)
	var targets []claimTarget
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		targets, err = engine.claimTargets(ctx, tx, root)
		return err
	})
	for _, want := range []claim.Token{implA, implB} {
		if !slices.ContainsFunc(targets, func(target claimTarget) bool { return target.role == claim.RoleImplementer && target.token == want }) {
			t.Errorf("the claims a request for every claim of %s reaches = %+v, want the implementer's %s among them", root.Key, targets, want)
		}
	}
}

// The last worker of a role on a task is read from that task's runs: b's implementer is impl-b,
// though a's open run of the implementer comes first in the store's order.
func TestTheLastWorkerOfARoleOnATaskIsThatTasksAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, implA, implB := twoImplementers(t, pool)
	var a, b claim.Token
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if a, err = engine.taskLastWorker(ctx, tx, root, "a", claim.RoleImplementer); err != nil {
			return err
		}
		b, err = engine.taskLastWorker(ctx, tx, root, "b", claim.RoleImplementer)
		return err
	})
	if a != implA || b != implB {
		t.Fatalf("the last implementers of tasks a and b = %q and %q, want %q and %q", a, b, implA, implB)
	}
}

// An architect's request names the run its route read of the task it acts on, and the fact refuses
// it only where another run of that task stands: a's step start after the route read b's run
// refuses nothing.
func TestARequestAboutOneTasksRunIsNotStaleForAnotherTasksStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, _, _ := twoImplementers(t, pool)
	architect := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
	var refusal *intake.Refusal
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		read, err := engine.store.OpenStep(ctx, tx, root.Key, root.Generation, "b")
		if err != nil {
			return err
		}
		if read.Place.Task != "b" {
			t.Fatalf("the route's read of task b's open step = %+v, want b's run", read)
		}
		refusal, err = engine.requestRefusal(ctx, tx, intake.SignOff{Issue: root.Key, By: architect, Generation: root.Generation, Entry: read, Task: "b"})
		return err
	})
	if refusal != nil {
		t.Fatalf("a sign-off of task b's run after task a's later start = %+v, want no refusal: a's start is no run of b", refusal)
	}
}

// The carried start of a wait on the children is held on the scope of the wait's owner, the task
// whose start it held, and named for that task's worker, not the first task's.
func TestACarriedWaitIsHeldOnItsOwnersScope(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, _, _ := twoImplementers(t, pool)
	var s TaskScope
	var role claim.Role
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, role, err = engine.TaskStepScope(ctx, tx, *issue, "b")
		return err
	})
	if s.Task() != "b" || role != claim.RoleImplementer {
		t.Fatalf("the scope of task b's carried start = task %q with role %q, want task b and the implementer", s.Task(), role)
	}
}
