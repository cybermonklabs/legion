package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// s5TakeTree is a tree the writer of a take writes in (writeTake, from takeCarried): a tree that
// runs, whose root LEGION-208 stands implementing, and a lingering tree, whose root LEGION-208 is done
// and lingers while its member LEGION-209 stands merging. build records the tree and answers the
// issue whose plan the test seeds, and the engine.
type s5TakeTree struct {
	name    string
	lingers bool
	build   func(t *testing.T, pool *pgxpool.Pool) (record.Issue, *Engine)
}

func s5TakeTrees() []s5TakeTree {
	return []s5TakeTree{
		{name: "a tree that runs", build: func(t *testing.T, pool *pgxpool.Pool) (record.Issue, *Engine) {
			return stepRoot(t, pool, phase.Implementing), noCheckEngine()
		}},
		{name: "a lingering tree", lingers: true, build: func(t *testing.T, pool *pgxpool.Pool) (record.Issue, *Engine) {
			until := mergeCloseNow.Add(time.Hour)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 7, Status: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {})
			return child, New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
				Clock: func() time.Time { return mergeCloseNow }}, nil, testCore)
		}},
	}
}

// s5Written is what the writer of a take left in its transaction (s5WriteTake): its own answer, and
// the issue and its plan as the transaction then held them.
type s5Written struct {
	wrote error
	issue record.Issue
	plan  *record.StoredPlan
}

// s5WriteTake writes the take of the merge of task a of key, its own pull request #44 merged to main,
// with the take's writer (writeTake) in tree's kind and the core's final as given, on a's scope and
// the record's row of #44, in one fact's transaction (Engine.OpenFact) that is then rolled back, and
// answers what the writer left (s5Written). It reads the writer's write alone: the take's assertion
// (tookAsChosen) that follows the writer in takeCarried is not run.
func s5WriteTake(t *testing.T, pool *pgxpool.Pool, engine *Engine, tree s5TakeTree, key string, final bool) s5Written {
	t.Helper()
	write := func(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, final bool) error {
		return engine.writeTake(ctx, tx, s, pr, tree.lingers, final)
	}
	var got s5Written
	err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("%s is not recorded", key)
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "a")
		if err != nil {
			return err
		}
		pr, err := engine.store.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 44)
		if err != nil {
			return err
		}
		if pr == nil || !record.IssueMerged(pr) {
			return fmt.Errorf("premise: a's own pull request #44 is %+v, want it merged to main", pr)
		}
		if got.wrote = write(ctx, tx, s, pr, final); got.wrote != nil {
			return errReaderRolledBack
		}
		written, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		got.issue = *written
		if got.plan, err = engine.store.Plan(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		return errReaderRolledBack
	})
	if !errors.Is(err, errReaderRolledBack) {
		t.Fatalf("the transaction of the take of a's merge: %v", err)
	}
	return got
}

// The workflow core alone decides whether the take of a task's merge is the issue's
// last, and the writer of the take applies that decision (takeCarried) and does not judge it again
// from the plan. A take before the issue's last (final false) ends its task alone, done at its merge,
// and writes no own state of the issue's, even where the plan as the record holds it after the take
// would put the issue in verifying (every other task done, ownStateAfter). Here b stands done at its
// merge with its own pull request merged, a stands at its merge with its own merged, and the take of
// a's merge the writer is given is early. The writer (writeTake), in a tree that runs and in a
// lingering tree, answers no error and leaves a done at its merge, the issue's own
// state none (not verifying and not done), the issue out of verifying, and no task named as the one
// a verifying stands over. That record disagrees with the core, and the take's assertion refuses it
// after the writer (tookAsChosen, TestAnEarlyTakeWhoseRecordEndsTheIssueFailsTheFact), so the test
// reads the writer's write alone, in a transaction it rolls back.
//
// The fault this catches is a writer that judges the take from the plan (moveTask's ownStateAfter on
// the move to verifying), under which the early take writes the issue verifying over a.
func TestAnEarlyTakeWritesNoOwnStateWhereThePlanWouldVerify(t *testing.T) {
	t.Parallel()
	for _, tree := range s5TakeTrees() {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			issue, engine := tree.build(t, pool)
			s5Merges(t, pool, issue, s5TaskA(record.TaskRunning, s5AtMergePlace), s5Siblings()[1], "a")
			got := s5WriteTake(t, pool, engine, tree, issue.Key, false)
			if got.wrote != nil {
				t.Fatalf("the early take of a's merge on %s answered %v, want it written", issue.Key, got.wrote)
			}
			if got.plan == nil {
				t.Fatalf("after the early take of a's merge %s holds no plan", issue.Key)
			}
			if own := ownStateAfter(record.IssueVerifying, walksOf(issue.Key, got.plan)); own != record.IssueVerifying {
				t.Fatalf("premise: the plan of %s after a's take puts it in %q, want verifying: every task of it done", issue.Key, own)
			}
			if a, ok := got.plan.TaskOf("a"); !ok || a.State != record.TaskDone || a.Place != s5AtMergePlace {
				t.Fatalf("after the early take of a's merge task a stands %+v, want done at its merge", a)
			}
			if got.issue.OwnState != record.IssueStateNone || got.issue.Phase == phase.Verifying {
				t.Fatalf("after the early take of a's merge %s stands %s with own state %q, want own state none and out of verifying: only the core's final take writes verifying",
					issue.Key, got.issue.Phase, got.issue.OwnState)
			}
			for _, task := range got.plan.Tasks {
				if task.VerifyingOver {
					t.Fatalf("after the early take of a's merge task %s of %s is named as the task a verifying stands over, want none", task.Task, issue.Key)
				}
			}
		})
	}
}

// A take of a task's merge before the issue's last starts each task whose needs
// that merge made done once. In a tree that runs the take's writer starts it (writeTake's
// startReady); in a lingering tree no task starts. The apply's settle starts nothing
// more for the take: Save queues no move past a task's last step for a take (queueReady, runReady).
// Here a merges by itself (merges="true") and b needs a, waiting at no act, and GitHub's merge of a's
// own pull request at a's merge is the core's early take. A start of b moves it to its first step,
// waiting for the join of its needs (record.StepWaitJoin), and queues one task_branch row at its
// join attempt, which each start raises.
//
// The fault this catches is the settle's start of the tasks a take made ready (Save's queueReady for
// a take, then runReady), which starts b in the lingering tree, where the take's writer starts none.
// Its control is the tree that runs, where b starts once, by the take's writer.
func TestAnEarlyTakeStartsEachTaskItMadeReadyOnce(t *testing.T) {
	t.Parallel()
	for _, tree := range s5TakeTrees() {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			issue, engine := tree.build(t, pool)
			a := s5TaskA(record.TaskRunning, s5AtMergePlace)
			a.merges = true
			s5Merges(t, pool, issue, a, s5Sibling{name: "b needs a", early: true, b: &planTask{id: "b", steps: []string{"implementer"},
				agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskWaiting}})
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "s5-ready-merged-a",
				intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-a", HeadSHA: "head-a"}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply a's merge: %v", err)
			}
			tasks := tasksIn(planNow(t, pool, issue.Key))
			if a := tasks["a"]; a.State != record.TaskDone || a.Place != s5AtMergePlace {
				t.Fatalf("premise: after a's merge task a stands %s at %+v, want done at its merge: the core took its merge", a.State, a.Place)
			}
			if got := storedIssue(t, pool, issue.Key); got.OwnState != record.IssueStateNone || got.Phase == phase.Verifying {
				t.Fatalf("premise: after a's merge %s stands %s with own state %q, want it out of verifying: b was unfinished, so the take was early",
					issue.Key, got.Phase, got.OwnState)
			}
			b, rows := tasks["b"], joinRowAttempts(t, pool, issue.Key, "b")
			if tree.lingers {
				if b.State != record.TaskWaiting || b.JoinAttempt != 0 || len(rows) != 0 {
					t.Fatalf("after a's early take in the lingering tree task b stands %s at %+v, join attempt %d, task_branch rows at attempts %v; want it still waiting, never started: no task starts while the tree lingers",
						b.State, b.Place, b.JoinAttempt, rows)
				}
				return
			}
			if b.State != record.TaskRunning || b.Place != stepPlace(1) || b.StepWait != record.StepWaitJoin || b.JoinAttempt != 1 || !slices.Equal(rows, []int{1}) {
				t.Fatalf("after a's early take task b stands %s at %+v waiting %q, join attempt %d, task_branch rows at attempts %v; want it started once: at its first step, waiting for its join at attempt 1, one row",
					b.State, b.Place, b.StepWait, b.JoinAttempt, rows)
			}
		})
	}
}

// The writer applies the core's final decision without recomputing it from the plan: the core's
// lastToFinish and the take writer's end of the change (changeMerged) count the same tasks finished,
// so the issue never enters verifying while its open next change and the defect it carries stay
// unmerged. Here a, which needs b and merges, stands at its merge on the issue's own branch, and b,
// which a needs and so merges nothing, stands at its step; the issue works its next change, which
// carries a defect. With b attested, so done, GitHub's merge of a's pull request is the core's final
// take: a done at its merge, the issue in verifying, the change cleared and its defect merged. With b
// passed and not yet attested, the take is early (the core's final move counts only done tasks,
// R24): a done at its merge, the issue out of verifying, the change still open and its defect still
// owed, not dropped.
//
// The faults this catches: a second judgment of the issue's last take by the writer of the change's
// end, under which the done sibling's take leaves the change open and its defect unmerged while the
// issue verifies; and the writer's own verifying beside a passed sibling, which enters verifying
// over an attestation that is still pending.
func TestAFinalTakeOverAPassedSiblingEndsTheOpenChange(t *testing.T) {
	t.Parallel()
	for _, sibling := range []struct {
		name  string
		state record.TaskState
		final bool
	}{
		{name: "an attested sibling, done", state: record.TaskDone, final: true},
		{name: "a passed sibling not yet attested", state: record.TaskPassed},
	} {
		t.Run(sibling.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			// The root is recorded as seedRoot records it, but with no plan of its own (seedIssue, not
			// seedAt): seedAt stands it at merging on the default plan, whose task default, at its merge
			// on the issue's own branch, would stay beside a and b, an unfinished task that makes a's take
			// early.
			root := record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
				Title: "root", Phase: phase.Merging, Generation: waitGeneration, NextChange: waitGeneration, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
			seedIssue(t, rig.pool, root)
			seedTreeLifecycle(t, rig.pool, waitRoot)
			seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
			seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber,
				Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne, Failing: []string{}})
			branch := claim.IssueBranch(root.Key)
			seedTasks(t, rig.pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskRunning, place: s5AtMergePlace},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: sibling.state, place: stepPlace(1)})
			seedTaskBranch(t, rig.pool, root.Key, "a", branch)
			seedTaskBranch(t, rig.pool, root.Key, "b", branch+".b")
			id := rig.seedDefect(root.Key, "The earlier change left the widget enabled.")
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.CarryDefects(t.Context(), tx, root.Key, root.Generation, "a", []int64{id}); err != nil {
					return err
				}
				return records.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
			})
			if tasks := slices.Sorted(maps.Keys(tasksOf(t, rig.pool, rig.engine, root.Key))); !slices.Equal(tasks, []string{"a", "b"}) {
				t.Fatalf("premise: %s's plan holds the tasks %v, want a and b alone", root.Key, tasks)
			}
			if got := storedIssue(t, rig.pool, root.Key); got.NextChange != root.Generation {
				t.Fatalf("premise: %s works change %d, want its open change %d", root.Key, got.NextChange, root.Generation)
			}
			rig.mergeRoot()
			if a := mergeTaskState(t, rig.pool, root, "a"); a != record.TaskDone {
				t.Fatalf("premise: after a's merge task a stands %q, want done: the core took its merge", a)
			}
			var merged bool
			if err := rig.pool.QueryRow(t.Context(), `select merged_at is not null from defects where id = $1`, id).Scan(&merged); err != nil {
				t.Fatal(err)
			}
			got := storedIssue(t, rig.pool, root.Key)
			verifying := got.Phase == phase.Verifying || got.OwnState == record.IssueVerifying
			if sibling.final && (!merged || got.NextChange != 0 || !verifying) {
				t.Fatalf("after the final take of a's merge beside a done b, %s works change %d, stands in %s (own state %q) and the change's defect is merged: %t; want the change cleared, its defect merged and the issue verifying",
					root.Key, got.NextChange, got.Phase, got.OwnState, merged)
			}
			if !sibling.final && (merged || got.NextChange != root.Generation || verifying) {
				t.Fatalf("after the early take of a's merge beside a passed b, %s works change %d, stands in %s (own state %q) and the change's defect is merged: %t; want the change %d still open, its defect still owed and the issue out of verifying",
					root.Key, got.NextChange, got.Phase, got.OwnState, merged, root.Generation)
			}
		})
	}
}

// The core's final take ends the work of every task, so in either tree its one tail
// (verifyingEntered, the tail of the issue-final move with no take too) drops the merge forward and
// the forward read the record holds for the pull request of each task of the issue
// (clearMergeForward). Here b stands done at its merge with its own pull request #45 merged and a
// forward read still kept on it, and GitHub's merge of a's own pull request at a's merge is the
// core's final take: the issue stands in verifying and #45 holds no forward read.
//
// The fault this catches is a final take whose writer skips the cleanup, as the lingering tree's own
// writer did before the take had one writer (takeLingering), under which #45 keeps its forward read
// while the issue verifies.
func TestAFinalTakeClearsTheMergeForwardOfEachTask(t *testing.T) {
	t.Parallel()
	for _, tree := range s5TakeTrees() {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			issue, engine := tree.build(t, pool)
			pulls := s5Merges(t, pool, issue, s5TaskA(record.TaskRunning, s5AtMergePlace), s5Siblings()[1])
			b := pulls["b"]
			b.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "obs-b", Generation: issue.Generation, Task: "b",
				Repo: b.Repo, Number: b.Number, BaseBranch: "main", Head: b.HeadSHA}}
			seedPR(t, pool, b)
			if kept := pullRequestsOf(t, pool, issue.Key)[b.Number]; kept.ForwardRead == nil {
				t.Fatalf("premise: b's pull request #%d holds no forward read before a's merge", b.Number)
			}
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "s5-cleared-merged-a",
				intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-a", HeadSHA: "head-a"}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply a's merge: %v", err)
			}
			if got := storedIssue(t, pool, issue.Key); got.Phase != phase.Verifying {
				t.Fatalf("premise: after a's last take %s stands %s, want verifying", issue.Key, got.Phase)
			}
			if kept := pullRequestsOf(t, pool, issue.Key)[b.Number]; kept.ForwardRead != nil {
				t.Fatalf("after a's last take b's pull request #%d holds the forward read %+v, want none: the final take ends the work of every task",
					b.Number, kept.ForwardRead)
			}
		})
	}
}
