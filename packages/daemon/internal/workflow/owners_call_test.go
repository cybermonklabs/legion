package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// treeArchitectsRead is what an architect route reads of key for the architect of key's tree root
// (api's architectForIssue and openStep): that architect's claim, the issue's generation and the
// run of the step it stands in. The daemon serves its routes only once it has booted, so the read
// comes after the boot's open of each run no start counted, by engine, the scenario's daemon
// (bootBefore): a run the release before started is read as the boot opened it, as its fact reads
// it.
func treeArchitectsRead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (claim.Token, uint64, record.StepEntry) {
	t.Helper()
	bootBefore(t, pool, engine)
	records := record.NewStore()
	var issue *record.Issue
	var entry record.StepEntry
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the route's read of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if issue, err = records.Issue(ctx, tx, key); err != nil {
		t.Fatalf("the route's read of %s: %v", key, err)
	}
	if issue != nil {
		if entry, err = openStepNow(ctx, tx, records, key); err != nil {
			t.Fatalf("the route's read of %s's open step: %v", key, err)
		}
	}

	if issue == nil {
		t.Fatalf("the route's read: %s is not recorded", key)
	}
	return claim.Token(treeRoleToken(t, issue.Tree, claim.RoleArchitect)), issue.Generation, entry
}

// rootsSignOff is the sign_off of key by its tree root's architect, as the route of engine's daemon
// builds it.
func rootsSignOff(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) intake.SignOff {
	t.Helper()
	by, generation, entry := treeArchitectsRead(t, pool, engine, key)
	return intake.SignOff{Issue: key, By: by, Generation: generation, Entry: entry}
}

// rootsMoveBack is the request_backward_move of key to to by its tree root's architect, as the
// route of engine's daemon builds it.
func rootsMoveBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, to phase.Phase, reason string) intake.BackwardMove {
	t.Helper()
	by, generation, entry := treeArchitectsRead(t, pool, engine, key)
	return intake.BackwardMove{Issue: key, Requester: claim.RoleArchitect, To: to, Reason: reason, By: by, Generation: generation, Entry: entry}
}

// otherRoot is the root LEGION-300 of a tree of its own, standing at admitted, generation 1: the
// tree an adoption moves an issue of LEGION-208's into.
func otherRoot(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	root := record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-300",
		Project: "LEGION", Title: "another root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	return root
}

// adoptInto moves key into root's tree as production's adoption writes it (moveIntoTree), at the
// issue's next generation.
func adoptInto(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, root record.Issue) {
	t.Helper()
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.moveIntoTree(ctx, tx, issue, root, intake.AdoptedChild{Issue: issue.Key, Parent: root.Key})
	})
}

// todoChild is a child of LEGION-208 at the status todo, the record a release or a person's todo
// leaves it at, standing at admitted.
func todoChild(t *testing.T, pool *pgxpool.Pool, key string) record.Issue {
	t.Helper()
	child := stepChild(t, pool, key, phase.Admitted, nil)
	child.Status, child.DispatchStatus = "todo", "todo"
	seedIssue(t, pool, child)
	return child
}

// assertStopRefused fails unless result is exactly want, left unspent so the same stop applies
// again when asked again (its processed mark gone), and key stands as before stood.
func assertStopRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string, result intake.Result, want *intake.Refusal, before recordAt) {
	t.Helper()
	if !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the stop = %+v, want the refusal %+v", result.Refusal, want)
	}
	if !result.Unspent || processed(t, pool, id) {
		t.Fatalf("the refused stop %s is spent (unspent %v), want it unspent and unmarked", id, result.Unspent)
	}
	if after := standingOf(t, pool, engine, key, true); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused stop changed %s:\n before %+v\n after  %+v", key, before, after)
	}
}

// The route of register_plan judges the giver and the generation on reads it takes before the
// fact lock (api's planOwner): the record, or, for an issue the daemon has not recorded, Dispatch's
// parent chain and status, with generation 0. The fact judges both again on the record it reads. A
// plan given at generation 0 waits there for the first step of an issue the daemon recorded since
// only while that issue stands before its first step with no plan rows at its own generation; once
// that step took a plan, the plan is refused PLAN_STALE_GENERATION, and the owner's plan given
// again at the recorded generation meets the rules of a later version. A giver that owns the issue
// no longer is refused ISSUE_OUTSIDE_TREE. Each refusal writes nothing and leaves the fact
// unspent.
func TestAnOwnersPlanIsJudgedOnTheRecordItsFactReads(t *testing.T) {
	t.Parallel()
	widget := func(t *testing.T) plan.Task { return givenTask(t, "Build the widget.", "implementer", "reviewer") }

	t.Run("control: a plan given at generation 0 for a child recorded since that has not started waits for its first step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		mustTake(t, "the plan at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 1), ownersPlan(t, "LEGION-209", 0, 1, widget(t))))
		firstStep(t, pool, engine, "LEGION-209")
		if after := walkStandingOf(t, pool, engine, "LEGION-209", 1); after.phase != phase.Implementing {
			t.Fatalf("the child walks %+v, want the plan given at generation 0 walked from implementing", after)
		}
	})

	t.Run("a plan given at generation 0 after the child's first step took the default steps: PLAN_STALE_GENERATION, then the later-version rules", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		firstStep(t, pool, engine, "LEGION-209")
		id := planID("LEGION-209", 0, 1)
		before, running := planStandingOf(t, pool, engine, "LEGION-209", 0), planStandingOf(t, pool, engine, "LEGION-209", 1)

		result := apply(id, ownersPlan(t, "LEGION-209", 0, 1, widget(t)))

		assertPlanRefusal(t, pool, engine, "LEGION-209", 0, id, result, intake.PlanStaleGeneration("LEGION-209", 0, 1), before)
		if now := planStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(now, running) {
			t.Fatalf("the refused plan changed the running generation:\n before %+v\n after  %+v", running, now)
		}
		// Given again at the generation the record holds, the plan meets the rules of a later
		// version over the default steps, which the child already runs: it would remove default,
		// whose branch and run are implementation work.
		again := apply(planID("LEGION-209", 1, 1), ownersPlan(t, "LEGION-209", 1, 1, widget(t)))
		if want := intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved(plan.DefaultTask,
			[]string{"the branch " + claim.IssueBranch("LEGION-209"), "a run of step 1"})}); !reflect.DeepEqual(again.Refusal, want) {
			t.Fatalf("the plan given again at generation 1 = %+v, want %+v", again.Refusal, want)
		}
	})

	t.Run("a plan given at generation 0 for a child the daemon recorded since in another tree: ISSUE_OUTSIDE_TREE", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, "LEGION-300", "LEGION-300")
		recordedAt(t, pool, "LEGION-209", "LEGION-300")
		id := planID("LEGION-209", 0, 1)
		before := planStandingOf(t, pool, engine, "LEGION-209", 0)

		given := ownersPlan(t, "LEGION-209", 0, 1, widget(t))
		result := applyFacts(t, pool, engine)(id, given)

		assertPlanRefusal(t, pool, engine, "LEGION-209", 0, id, result, intake.IssueOutsideTree("LEGION-209", given.GivenBy, "register_plan"), before)
	})

	for _, left := range []bool{false, true} {
		name := "control: a sub-architect's plan for an issue of its tree is taken"
		if left {
			name = "the sub-architect's own issue left the tree before the plan: ISSUE_OUTSIDE_TREE at the same generation"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			stepRoot(t, pool, phase.Implementing)
			sub := todoChild(t, pool, "LEGION-209")
			target := stepChild(t, pool, "LEGION-210", phase.Admitted, nil)
			given := ownersPlan(t, target.Key, target.Generation, 1, widget(t))
			given.GivenBy = claim.Token(treeRoleToken(t, sub.Key, claim.RoleArchitect))
			id := planID(target.Key, target.Generation, 1)
			if left {
				adoptInto(t, pool, engine, sub.Key, otherRoot(t, pool))
			}
			before := planStandingOf(t, pool, engine, target.Key, target.Generation)
			result := applyFacts(t, pool, engine)(id, given)
			if !left {
				mustTake(t, "the sub-architect's plan", result)
				return
			}
			assertPlanRefusal(t, pool, engine, target.Key, target.Generation, id, result, intake.IssueOutsideTree(target.Key, given.GivenBy, "register_plan"), before)
		})
	}
}
