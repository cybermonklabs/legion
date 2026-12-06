package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A move back that reaches no task is refused BACKWARD_REFUSED, as one of a plan of one task by a
// role that runs none of its acts is (backwardRefusal), and moves neither task: a merger that runs
// no act of either task while both merge, and the architect while no task stands at accepting.
// The fault it catches is a move that reaches no task answered as taken, which its caller cannot
// tell from a move that happened (its control: the zero scope answered with no refusal).
func TestABackwardMoveWithoutAStepNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		requester claim.Role
		words     string
	}{
		{claim.RoleMerger, "the merger runs no act of any task of LEGION-208 while several of its tasks merge"},
		{claim.RoleArchitect, "no task of LEGION-208 stands at accepting while several of its tasks merge"},
	} {
		t.Run(string(tc.requester), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Retro)
			seedMergingPair(t, pool, root, atRetro, atRetro, false)
			before := tasksOf(t, pool, engine, root.Key)
			move := intake.BackwardMove{Issue: root.Key, Requester: tc.requester, To: phase.Implementing, Reason: "Return to implementation."}
			if tc.requester == claim.RoleArchitect {
				move = rootsMoveBack(t, pool, engine, root.Key, move.To, move.Reason)
			}
			result := applyFacts(t, pool, engine)("move-without-task", move)
			if refusalCode(result) != "BACKWARD_REFUSED" || !strings.Contains(result.Refusal.Message, tc.words) {
				t.Fatalf("the %s's move without a task = %+v, want BACKWARD_REFUSED saying %q", tc.requester, result.Refusal, tc.words)
			}
			if got := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
				t.Fatalf("tasks after the move = %+v, want them unchanged from %+v", got, before)
			}
		})
	}
}

// The sign-off of a parent in awaiting_children is refused WAITING_ON_CHILDREN from the issue
// alone where no task stands at the wait, as it is where one does (waitingRefusal): the parent
// stands in no phase a sign-off acts on, and the refusal names its open child. Nothing is written.
// The fault it catches is a sign-off that reaches no task answered as taken (its control: the
// zero scope answered with no refusal).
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
	result := applyFacts(t, pool, engine)("sign-off-without-task", intake.SignOff{
		Issue: root.Key, By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: entry,
	})
	if refusalCode(result) != waitingOnChildren || !strings.Contains(result.Refusal.Message, cwChild) {
		t.Fatalf("the sign-off without a task = %+v, want %s naming the open child %s", result.Refusal, waitingOnChildren, cwChild)
	}
	if got := issueOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
		t.Fatalf("parent after the sign-off = %+v, want it unchanged from %+v", got, before)
	}
	if got := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, tasks) {
		t.Fatalf("tasks after the sign-off = %+v, want them unchanged from %+v", got, tasks)
	}
	assertOutboxKinds(t, pool, nil)
}

// A failed claim of a role whose work names no task of a plan of several, on an issue no task of
// which stands where it stands, is told: the architect gets the worker-died that says nothing names
// the claim's task and nothing is held, as it gets for a role that does not work the issue's
// phase, and nothing is held. An operator's restart of that role that names no task is refused
// PHASE_NOT_RESTARTED, saying the same (noTaskOfClaim). The fault it catches is a fact that reaches
// no task dropped with a log line and answered as taken (its control: the zero scope's early
// return, under which the architect is told nothing and the restart is taken).
func TestAFailedClaimThatReachesNoTaskIsToldWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Accepting)
	seedMergingPair(t, pool, root, atRetro, atRetro, false)
	before := tasksOf(t, pool, engine, root.Key)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "the tester's failed claim", apply("tester-failed", intake.ClaimFailed{
		Issue: root.Key, Role: claim.RoleTester, Reason: "the process died", Cause: supervise.CauseDied,
	}))
	died := noticesOfKind(t, pool, root.Key, "worker-died")
	if len(died) != 1 || died[0].Role != claim.RoleTester || !strings.Contains(died[0].Reason, "nothing is held") {
		t.Fatalf("worker-died notices of %s = %+v, want one of the tester saying nothing is held", root.Key, died)
	}
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting || got.Hold != nil {
		t.Fatalf("%s after the failed claim stands in %s (hold %+v), want accepting with no hold", root.Key, got.Phase, got.Hold)
	}
	if got := tasksOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
		t.Fatalf("tasks after the failed claim = %+v, want them unchanged from %+v", got, before)
	}
	result := apply("tester-restart", intake.RestartPhase{Issue: root.Key, Role: claim.RoleTester})
	if refusalCode(result) != "PHASE_NOT_RESTARTED" || !strings.Contains(result.Refusal.Message, "nothing names the task of "+root.Key) {
		t.Fatalf("the operator's restart of the tester = %+v, want PHASE_NOT_RESTARTED saying nothing names the claim's task", result.Refusal)
	}
}

// A person's todo on a held root no task of which stands held, while several of its tasks merge,
// releases nothing, and says so: the hold stands, and the board is put back at the status the
// record keeps with the reason posted beside it, as for a root held before its retro. The fault it
// catches is a todo that leaves the hold with nobody told (its control: the zero scope's early
// return, under which no status write is queued).
func TestATodoOnAHeldRootThatReachesNoTaskSaysWhyItStaysHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	holdFrom(t, pool, root.Key, phase.Implementing)
	seedMergingPair(t, pool, root, atRetro, atRetro, false)
	mustTake(t, "the person's todo", applyFacts(t, pool, engine)("root-todo", intake.DispatchIssue{
		Key: root.Key, ResolvedRepo: root.GitHubRepo, Seq: 2, Type: "issue.updated", Status: "todo", Title: root.Title, Rank: root.Rank,
	}))
	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Implementing {
		t.Fatalf("%s after the todo stands in %s (hold %+v), want held from implementing still", root.Key, got.Phase, got.Hold)
	}
	writes := statusWrites(t, pool, root.Key)
	if len(writes) != 1 || writes[0].Status != root.Status || writes[0].ObservedStatus != "todo" || !strings.Contains(writes[0].Reason, "stays held") {
		t.Fatalf("status writes of %s = %+v, want one that puts back %s over the todo and says why it stays held", root.Key, writes, root.Status)
	}
}

// A promotion has no phase work to give a role whose step it names no task of while several tasks
// merge. The control restores the one-merge fallback, which fails the promotion's scope read.
func TestAPromotionOfARoleWithoutAStepNamesNoTaskWhileSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedMergingPair(t, pool, root, stepPlace(1), stepPlace(1), false)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, ok, err := engine.PromotedScope(ctx, tx, issue, record.ClaimWork{Role: claim.RoleReviewer})
		if err == nil && ok {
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
