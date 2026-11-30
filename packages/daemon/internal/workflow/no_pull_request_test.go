package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// rootWithNoPullRequest is the root LEGION-208 at admitted, generation 1, whose plan names words,
// with no pull request record.
func rootWithNoPullRequest(t *testing.T, pool *pgxpool.Pool, words ...string) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	dropPullRequest(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, words...)
	return root
}

// testerPassesIntoRetro opens key's gate and passes the tester's step, the last step of its plan
// `tester`, into its retro.
func testerPassesIntoRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
}

// putPullRequest records key's pull request sjawhar/legion#42 in state.
func putPullRequest(t *testing.T, pool *pgxpool.Pool, key string, state record.PullRequestState) {
	t.Helper()
	pr := record.PullRequest{State: state, Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key, HeadSHA: "head-42", Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA = "merge-42"
	}
	seedPR(t, pool, pr)
}

// dropPullRequest removes key's pull request record, as a rename collision does.
func dropPullRequest(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "delete from pull_requests where issue = $1", key); err != nil {
		t.Fatalf("delete the pull request of %s: %v", key, err)
	}
}

// endsRetro completes key's retro, which stands as its run's.
func endsRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	move(t, pool, engine, key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
}

// assertDoneWithNoMerge fails t unless key's retro's end made it done, with its task done, no
// merger started, Dispatch's status done queued once, and no production check.
func assertDoneWithNoMerge(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	if got := issueOf(t, pool, engine, key); got.Phase != phase.Done {
		t.Fatalf("%s after its retro stands in %s, want done", key, got.Phase)
	}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskDone {
		t.Fatalf("task a of %s after its retro is %s, want done", key, task.State)
	}
	if starts := roleStartsOf(t, pool, key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("%s's retro wrote %d starts of the merger, want none: its task had no pull request when its last step passed", key, len(starts))
	}
	var done int
	for _, write := range statusWrites(t, pool, key) {
		if write.Status == "done" {
			done++
		}
	}
	if done != 1 {
		t.Fatalf("%s's retro queued %d status writes of done, want one", key, done)
	}
	if check := productionCheck(t, pool, key); check != nil {
		t.Fatalf("%s holds the production check %+v, want none: its task has no merge", key, check)
	}
}

// assertMerging fails t unless key stands in merging at its merge's place, with merges merger
// starts written.
func assertMerging(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, merges int) {
	t.Helper()
	assertWalksAt(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	if starts := roleStartsOf(t, pool, key, claim.RoleMerger); len(starts) != merges {
		t.Fatalf("%s's retro wrote %d starts of the merger, want %d", key, len(starts), merges)
	}
}

// The merge is decided by the pull request record the issue has when its task's last step passes
// (storeMergeDecision), and the retro's end reads that decision (retroDecision), not the record at
// that moment. A task with no pull request then has no merge: its retro's end makes it done, with
// its task done, no merger started, Dispatch's status done queued once and no production check,
// also where a record, a merged one among them, is put during its retro. A task with a pull
// request record then moves to its merge, also where the record is gone during the retro, after
// the merger's move back out of merging, and for a parent whose pass entered the hold before its
// retro. The controls are these mutations: the row from retro to done taken out (row 1 waits at
// merging), the decision read from the record at the move (rows 2 and 3), a writer at every move
// into the retro (row 5), a writer on the arrival in the retro alone (row 6), and a close that
// opens a check from the record at the close (row 7, where testEngine's deployment checks in
// production).
func TestATaskWithNoPullRequestIsDoneWhenItsRetroEnds(t *testing.T) {
	t.Parallel()
	t.Run("1 no pull request at the last step nor at the retro's end: done", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		testerPassesIntoRetro(t, pool, engine, root.Key)
		endsRetro(t, pool, engine, root.Key)
		assertDoneWithNoMerge(t, pool, engine, root.Key)
	})

	t.Run("2 no pull request at the last step, a record put during the retro: done", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		testerPassesIntoRetro(t, pool, engine, root.Key)
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		endsRetro(t, pool, engine, root.Key)
		assertDoneWithNoMerge(t, pool, engine, root.Key)
	})

	t.Run("3 a pull request at the last step, its record gone during the retro: merging", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		testerPassesIntoRetro(t, pool, engine, root.Key)
		dropPullRequest(t, pool, root.Key)
		endsRetro(t, pool, engine, root.Key)
		assertMerging(t, pool, engine, root.Key, 1)
	})

	t.Run("4 a pull request at both: merging", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		testerPassesIntoRetro(t, pool, engine, root.Key)
		endsRetro(t, pool, engine, root.Key)
		assertMerging(t, pool, engine, root.Key, 1)
	})

	t.Run("5 the merger's move back out of merging, its record gone: merging again", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		testerPassesIntoRetro(t, pool, engine, root.Key)
		dropPullRequest(t, pool, root.Key)
		endsRetro(t, pool, engine, root.Key)
		assertMerging(t, pool, engine, root.Key, 1)
		if result := applyFacts(t, pool, engine)("merger-moves-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleMerger, To: phase.Retro,
			Reason: "the retro missed a finding"}); result.Refusal != nil {
			t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
		}
		endsRetro(t, pool, engine, root.Key)
		// The merger the first merge started is still the merge's; the move goes to its merge again.
		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	})

	t.Run("6 a parent held before its retro, its record removed, its child's leave: merging", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		testerPassesIntoRetro(t, pool, engine, root.Key)
		if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) || held.Hold.From != phase.Retro {
			t.Fatalf("%s after its last step stands in %s with hold %+v, want held from retro for its children", root.Key, held.Phase, held.Hold)
		}
		dropPullRequest(t, pool, root.Key)
		childLeavesDone(t, pool, engine)
		endsRetro(t, pool, engine, root.Key)
		assertMerging(t, pool, engine, root.Key, 1)
	})

	t.Run("7 a merged record put during the retro: done, and no check", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		testerPassesIntoRetro(t, pool, engine, root.Key)
		putPullRequest(t, pool, root.Key, record.PullRequestMerged)
		endsRetro(t, pool, engine, root.Key)
		assertDoneWithNoMerge(t, pool, engine, root.Key)
	})
}

// A hand-over of a running task to a new generation (record.CarryPlan with its run carried, as
// admission's hand-over does) keeps the issue's row, and with it whether the issue had a pull
// request record when its task's last step passed and the run that value names: the task keeps
// its id, and no new start of it resets the value. So a task with no pull request when its last
// step passed, a record put during its retro, and its run carried to generation 2 is done at its
// retro's end, with no merger and no production check. The control is a new start of the task at
// the hand-over that resets the value: the issue moves to merging.
func TestAHandedOverTaskKeepsWhetherItHadAPullRequestAtItsLastStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := rootWithNoPullRequest(t, pool, "tester")
	testerPassesIntoRetro(t, pool, engine, root.Key)
	putPullRequest(t, pool, root.Key, record.PullRequestOpen)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().CarryPlan(t.Context(), tx, root.Key, 1, 2, true)
	})
	execSQL(t, pool, `update issues set generation = 2 where key = $1`, root.Key)
	endsRetro(t, pool, engine, root.Key)
	assertDoneWithNoMerge(t, pool, engine, root.Key)
}

// reviewersVerdict is the reviewer's completion of its step of key with verdict, under the claim
// and at the entry its start wrote on its row, as the route hands it to the engine.
func reviewersVerdict(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, verdict string) intake.HandoffComplete {
	t.Helper()
	row := roleRowOf(t, pool, engine, key, claim.RoleReviewer)
	return intake.HandoffComplete{Issue: key, Role: claim.RoleReviewer, Claim: row.Claim, Generation: 1, Entry: row.Entry,
		Summary: "The plan names no rollback.", Commit: stepHead, Verdict: verdict, HandoffRecord: "review-1", HandoffVersion: 1}
}

// A step of the type review in a task with no pull request ends by its verdict, since no review
// on GitHub can decide it: on `planner reviewer`, the reviewer's fail stops the task, which has no
// step of the type implementation before the review to take the work, and the owner is told once
// with the task and the step; its pass starts the retro, which the owner does, since the task has
// no step of the type implementation. A fail at X that names the planner's step, returnTo 1, sends
// the work back, and after the planner reports Y the reviewer's next run is told the commit its run
// before read, ` Last reviewed commit: X.`. The controls are a reviewing case that sends every
// completion to settleRound, which leaves the issue at reviewing whatever the verdict; the
// reviewed commit cleared between the two runs, which fails the returned row; and a task-stopped
// notice that names neither the task nor the step, which fails the fail's row.
func TestAStepOfTheTypeReviewWithNoPullRequestEndsByItsVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict string
		check   func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
	}{
		{verdict: "fail", check: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
			if task := taskOf(t, pool, engine, key); task.State != record.TaskStopped {
				t.Fatalf("task a of %s after the reviewer's fail is %s, want stopped", key, task.State)
			}
			told := noticesOf(t, pool, key, "task-stopped")
			if len(told) != 1 || told[0].Role != claim.RoleReviewer || told[0].Phase != phase.Reviewing {
				t.Fatalf("the fail told %+v, want one task-stopped of step 2's role reviewer at reviewing", told)
			}
			for _, part := range []string{"task a of " + key + " was stopped", "step 2 (reviewer) failed"} {
				if !strings.Contains(told[0].Reason, part) {
					t.Fatalf("the fail told the owner %q, want it to name the task and the step, holding %q", told[0].Reason, part)
				}
			}
		}},
		{verdict: "pass", check: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
			assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
			if told := ownerSteps(t, pool, key); len(told) != 1 || told[0].Role != "" || told[0].Phase != phase.Retro {
				t.Fatalf("the pass told %+v, want one owner-step of the retro", told)
			}
		}},
	} {
		t.Run("the reviewer's "+tc.verdict, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := rootWithNoPullRequest(t, pool, "planner", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
			if result := applyFacts(t, pool, engine)(tc.verdict, reviewersVerdict(t, pool, engine, root.Key, tc.verdict)); result.Refusal != nil {
				t.Fatalf("the reviewer's %s was refused: %+v", tc.verdict, result.Refusal)
			}
			tc.check(t, pool, engine, root.Key)
		})
	}

	t.Run("the reviewer's fail at X naming the planner's step, its next run after Y", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "planner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
		fail := reviewersVerdict(t, pool, engine, root.Key, "fail")
		fail.Commit, fail.ReturnTo = reportedCommit, 1
		if result := applyFacts(t, pool, engine)("fail", fail); result.Refusal != nil {
			t.Fatalf("the reviewer's fail was refused: %+v", result.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Planning, stepPlace(1))
		move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{Issue: root.Key, Role: claim.RolePlanner,
			StepTask: "a", StepPlace: 1, HandoffCommit: "6666666666666666666666666666666666666666"})
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
		next := lastStartOf(t, pool, root.Key, claim.RoleReviewer)
		if line := reviewround.CommitLabel + ": " + reportedCommit + "."; !strings.Contains(next.Task, line) {
			t.Fatalf("the reviewer's next run's task is %q, want it to hold %q", next.Task, line)
		}
	})
}
