package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merger that runs no step cannot move either task back. The control restores the
// one-merge fallback, which errors instead of leaving both tasks at their own places.
func TestABackwardMoveWithoutAStepNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedMergingPair(t, pool, root, atRetro, atRetro, false)
	before := tasksOf(t, pool, engine, root.Key)
	mustTake(t, "the move without a task", applyFacts(t, pool, engine)("move-without-task", intake.BackwardMove{
		Issue: root.Key, Requester: claim.RoleMerger, To: phase.Implementing, Reason: "Return to implementation.",
	}))
	if got := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
		t.Fatalf("tasks after the move = %+v, want them unchanged from %+v", got, before)
	}
}

// A sign-off with no task makes no promise that admission returns a parent with no task at its wait.
func TestASignOffOfAWaitingParentNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := cwSeedWaiting(t, pool, cwParent, phase.Reviewing)
	seedMergingPair(t, pool, root, atMerge, atMerge, false)
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	before := issueOf(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	var entry record.StepEntry
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		var err error
		entry, err = engine.store.OpenStep(ctx, tx, issue.Key)
		return err
	})
	mustTake(t, "the sign-off without a task", applyFacts(t, pool, engine)("sign-off-without-task", intake.SignOff{
		Issue: root.Key, By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: entry,
	}))
	if got := issueOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
		t.Fatalf("parent after the sign-off = %+v, want it unchanged from %+v", got, before)
	}
	if got := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, tasks) {
		t.Fatalf("tasks after the sign-off = %+v, want them unchanged from %+v", got, tasks)
	}
	assertOutboxKinds(t, pool, nil)
}

// A promotion has no phase work to give a role that works neither task. The control
// restores the one-merge fallback, which fails the promotion's scope read.
func TestAPromotionOfARoleWithoutAStepNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedMergingPair(t, pool, root, stepPlace(1), stepPlace(1), false)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := engine.PromotedScope(ctx, tx, issue, claim.RoleReviewer)
		if err == nil && s.Task() != "" {
			t.Errorf("a promotion of the reviewer names task %q, want no task", s.Task())
		}
		return err
	})
}

// A readmitted orphan keeps its carried plan without writing either task as the plan of
// the whole run. The control restores the one-merge fallback, which fails the carry's
// transaction at the plan record write.
func TestACarriedPlanWriteNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
	seedMergingPair(t, pool, child, stepPlace(1), stepPlace(1), false)
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		carried := child
		carried.Generation++
		carried.Tree, carried.Parent = child.Key, nil
		if err := engine.store.PutIssue(ctx, tx, carried); err != nil {
			return err
		}
		if err := engine.store.CarryPlan(ctx, tx, child.Key, child.Generation, carried.Generation, true); err != nil {
			return err
		}
		return engine.WritePlan(ctx, tx, carried)
	})
	if got := issueRecord(t, pool, child.Key); got.Generation != child.Generation+1 || got.Tree != child.Key {
		t.Fatalf("readmitted orphan generation and tree = %d, %s; want %d, %s", got.Generation, got.Tree, child.Generation+1, child.Key)
	}
	if writes := planWrites(t, pool, child.Key); len(writes) != 0 {
		t.Fatalf("the carried plan wrote plan nodes %+v, want none", writes)
	}
}

// A person's done closes the issue without opening an issue-wide retro on either task,
// both before a retro starts and while one runs. The control restores the one-merge
// fallback, which fails the done transaction when the retro reads its scope.
func TestAPersonsCloseNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		place record.TaskPlace
	}{
		{"before retro", phase.Implementing, stepPlace(1)},
		{"in retro", phase.Retro, atRetro},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			root := stepRoot(t, r.pool, tc.phase)
			seedMergingPair(t, r.pool, root, tc.place, stepPlace(1), false)
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				if tc.phase == phase.Retro {
					return r.engine.store.MarkRetroStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, retroOpened)
				}
				return r.engine.store.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, retroOpened)
			})
			mark := r.mark(t)
			r.person(t, root.Key, record.DoneStatus)
			issueStandsIn(t, r.pool, root.Key, phase.Done)
			assertNoRetroQueued(t, r.pool, root.Key, mark)
		})
	}
}

// An issue at a phase neither task stands in has no task's line to report. The control
// restores the one-merge fallback, which fails the line read instead of returning no line.
func TestALineReadWithNoTaskAtTheIssuesPhaseNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Accepting)
	seedMergingPair(t, pool, root, atRetro, atRetro, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		line, err := LineOf(t.Context(), record.NewStore(), tx, root)
		if err == nil && len(line) != 0 {
			t.Errorf("line at the issue's phase = %v, want no task's line", line)
		}
		return err
	})
}

// An opened pull request on the issue's branch is not recorded before a task takes the
// branch. The control restores the one-merge fallback and errors while reading the branch's task.
func TestAPullRequestOpenedOnAnUnheldBranchNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting, merges: true},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting, merges: true})
	before := pullRequestsOf(t, pool, root.Key)
	mustTake(t, "the pull request opened before a task took the branch", applyFacts(t, pool, engine)("opened-without-task", intake.PullRequestOpened{
		Repo: root.GitHubRepo, Number: 46, Branch: claim.IssueBranch(root.Key), Base: "main", HeadSHA: "head-46", UpdatedAt: stepClock,
	}))
	if got := pullRequestsOf(t, pool, root.Key); !reflect.DeepEqual(got, before) {
		t.Fatalf("pull requests after the open = %+v, want them unchanged from %+v", got, before)
	}
}

// A missing pull request on a branch no task holds does not reach either task. The
// control restores the one-merge fallback, which fails the fact after finding its issue.
func TestAPullRequestReadOnAnUnheldBranchNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedMergingPair(t, pool, root, stepPlace(1), stepPlace(1), false)
	before := tasksOf(t, pool, engine, root.Key)
	mustTake(t, "the missing pull request on an unheld branch", applyFacts(t, pool, engine)("missing-without-task", intake.PullRequestMissing{
		Issue: root.Key, Repo: root.GitHubRepo, Branch: claim.IssueBranch(root.Key) + ".old",
	}))
	if got := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
		t.Fatalf("tasks after the missing pull request = %+v, want them unchanged from %+v", got, before)
	}
}
