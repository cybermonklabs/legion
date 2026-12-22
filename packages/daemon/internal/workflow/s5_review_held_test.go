package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S5 (INFRA-3570) under the hold of a plan's unrecorded needs (record.SinksHold): the workflow core
// steps nothing of such an issue (its load refuses it, corerun.ErrSubjectHeld), so a merge event of
// a task's own pull request decides nothing there, and the merge handler answers the merge itself.

// s5HeldMerges seeds issue's plan as s5Merges does, a and b, each with its own pull request (#44 for
// a, #45 for b); where held, it marks the plan as stored before intake recorded its tasks' needs
// (markedAsTheUpgradeMarks), so no one task takes the issue's merge while the other still works.
// The daemon then boots, which holds such an issue for its plan's unrecorded needs. It answers each
// task's pull request as seeded and the apply of the facts that follow.
func s5HeldMerges(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, a planTask, b *planTask, held bool) (map[string]record.PullRequest, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pulls := s5Merges(t, pool, issue, a, s5Sibling{b: b})
	if held {
		markedAsTheUpgradeMarks(t, pool, issue.Key, issue.Generation)
	}
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	if held {
		heldForSinks(t, pool, engine, issue.Key, "after the boot", "")
	}
	return pulls, applyFacts(t, pool, engine)
}

// s5MergedOwn is GitHub's merge to main of pr, a task's own pull request as s5Merges seeded it, at
// merge-<task>, half an hour after the run began.
func s5MergedOwn(pr record.PullRequest, task string) intake.PullRequestMerged {
	return intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: "merge-" + task, HeadSHA: "head-" + task,
		MergedAt: stepClock.Add(30 * time.Minute)}
}

// A person merges on GitHub the own pull request of task a, which still implements, while b stands at
// its merge: in an issue held for its plan's unrecorded needs the merge is an early own merge all the
// same, and the architect is told once (pr-merged) that #44 of task a merged while a was in
// implementing, not merging, as the merge handler told it before S5. Its redelivery tells nobody
// again, and the issue stays held.
//
// Control: the same merge in an issue whose plan records its needs, which is not held, where the
// core's early own merge tells the same words once.
//
// The fault it catches: the merge handler leaving the early own merge to the core's merge event
// alone, which the hold refuses (pastTheSinksHold), so the architect never learns that the work of a
// held issue's task is on main.
func TestAnEarlyOwnMergeInAHeldIssueTellsTheArchitect(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		name := "held"
		if !held {
			name = "not held"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			pulls, apply := s5HeldMerges(t, pool, engine, root, s5TaskA(record.TaskRunning, stepPlace(1)),
				s5BesideA(record.TaskRunning, s5AtMergePlace), held)
			merged := s5MergedOwn(pulls["a"], "a")
			for _, id := range []string{"s5-held-early-a-merged", "s5-held-early-a-merged-again"} {
				mustSpend(t, "GitHub's merge of a's own pull request ("+id+")", apply(id, merged))
				told := noticesOf(t, pool, root.Key, "pr-merged")
				if len(told) != 1 || told[0].Role != claim.RoleArchitect || !strings.Contains(told[0].Reason, "sjawhar/legion#44") ||
					!strings.Contains(told[0].Reason, `task "a"`) || !strings.Contains(told[0].Reason, "was in implementing, not merging") {
					t.Fatalf("after %s the pr-merged notices of %s are %+v, want one to the architect naming sjawhar/legion#44, task \"a\" and implementing",
						id, root.Key, told)
				}
			}
			if held {
				heldForSinks(t, pool, engine, root.Key, "after a's early merge", "")
			}
		})
	}
}

// s5OneWitness fails the test unless task of issue keeps want as its witness that its work is on
// main (record.TakenMergeOf), and the issue's generation holds that one taken-merge mark alone.
func s5OneWitness(t *testing.T, pool *pgxpool.Pool, issue record.Issue, task string, want record.TakenMerge, after string) {
	t.Helper()
	if n := s5TakenMerges(t, pool, issue); n != 1 {
		t.Fatalf("after %s %s holds %d taken-merge marks, want 1: task %s's", after, issue.Key, n, task)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		merge, held, err := record.TakenMergeOf(t.Context(), tx, issue.Key, issue.Generation, task)
		if err != nil {
			return err
		}
		if !held || merge != want {
			t.Errorf("after %s task %s's witness reads %+v (held %t), want %+v", after, task, merge, held, want)
		}
		return nil
	}); err != nil {
		t.Fatalf("read task %s's witness: %v", task, err)
	}
}

// A person merges on GitHub the own pull request #44 of task a, which still implements, while b
// stands at its merge, in an issue held for its plan's unrecorded needs: a keeps #44 as its witness
// that its work is on main (Task.TakenMerge, one taken-merge mark), as the core's early own merge
// keeps it outside a hold (keepWitness), so no later fail or move back returns a's work (R7, R12).
//
// Controls: the same merge in an issue that is not held, where the core keeps the witness; a that
// keeps another witness already (#43), which stays its one witness, since the record keeps a task's
// first witness alone and refuses a second (record.KeepTakenMerge); and a later take of a's merge,
// once version 2 ends the hold and a moves into its merge (the engine's handed entry), which keeps
// #44 and writes no second mark.
//
// The fault it catches: the held merge keeping no witness, 0 marks where 1 is wanted.
func TestAnEarlyOwnMergeInAHeldIssueKeepsItsWitness(t *testing.T) {
	t.Parallel()
	own := record.TakenMerge{Repo: "sjawhar/legion", Number: 44}
	earlier := record.TakenMerge{Repo: "sjawhar/legion", Number: 43}
	for _, tc := range []struct {
		name string
		held bool
		// earlier: a keeps #43 as its witness before the merge. later: version 2 ends the hold and
		// a's move into its merge takes #44.
		earlier, later bool
	}{
		{name: "held", held: true},
		{name: "not held"},
		{name: "held, a keeps a witness already", held: true, earlier: true},
		{name: "held, then a takes its merge", held: true, later: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			pulls, apply := s5HeldMerges(t, pool, engine, root, s5TaskA(record.TaskRunning, stepPlace(1)),
				s5BesideA(record.TaskRunning, s5AtMergePlace), tc.held)
			want := own
			if tc.earlier {
				want = earlier
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.KeepTakenMerge(t.Context(), record.NewStore(), tx, root.Key, root.Generation, "a", earlier)
				})
			}
			mustSpend(t, "GitHub's merge of a's own pull request", apply("s5-held-witness-a-merged", s5MergedOwn(pulls["a"], "a")))
			s5OneWitness(t, pool, root, "a", want, "a's early merge")
			if !tc.later {
				return
			}
			mustTake(t, "version 2", apply("s5-held-witness-version-2", laterVersion(t, root.Key, root.Generation, 2,
				plan.Task{ID: "a", Text: "Do a. Again.", Steps: []plan.Step{{Role: "implementer"}}},
				plan.Task{ID: "b", Text: "Do b.", Steps: []plan.Step{{Role: "implementer"}}})))
			if issue := storedIssue(t, pool, root.Key); record.HeldFor(issue, record.HoldPlanSinks) {
				t.Fatalf("premise: after version 2 %s stands held for its plan's unrecorded needs, want the version to end that hold", root.Key)
			}
			// The daemon boots again before a's move: the boot opens a run of each task the version
			// left at a step with none (OpenUncountedRuns), b at its merge among them.
			rebooted(t, pool)
			taskMovesRaw(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
			if a, b := mergeTaskState(t, pool, root, "a"), mergeTaskState(t, pool, root, "b"); a != record.TaskDone || b != record.TaskRunning {
				t.Fatalf("premise: after a's move into its merge a stands %q and b %q, want a done at its merge and b running", a, b)
			}
			s5OneWitness(t, pool, root, "a", own, "a's take of its merge")
		})
	}
}

// s5HeldTake seeds issue's plan: a at its merge, running, with its own open pull request #44 (into
// main, at head-a) on a branch of its own and its steps passed at head-a, and b waiting at no act
// with no branch, pull request or run, so b holds no implementation work and a version may drop it
// (intake.TaskWorkRemoved); the run started on the line of the retro beside the merge; and the plan
// marked as stored before intake recorded its tasks' needs (markedAsTheUpgradeMarks). The daemon
// boots, which holds the issue for its plan's unrecorded needs, as b is not done. A person then
// merges #44 on GitHub: the merge handler takes it as the held task's alone (takeHeldTaskMerge), a
// done at its merge, b still waiting, the issue still held. It answers the apply of the facts that
// follow.
func s5HeldTake(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) func(string, intake.Fact) intake.Result {
	t.Helper()
	seedTasks(t, pool, root.Key, root.Generation, s5TaskA(record.TaskRunning, s5AtMergePlace),
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskWaiting})
	var own record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		// The issue's branch holds only a's own pull request, not stepRoot's #42.
		if err := records.DeletePullRequest(ctx, tx, "sjawhar/legion", 42); err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"))
		if err != nil {
			return err
		}
		own = record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 44, Branch: branch,
			Base: "main", HeadSHA: "head-a", Failing: []string{}}
		if err := records.SetPassedHead(ctx, tx, root.Key, root.Generation, "a", "head-a"); err != nil {
			return err
		}
		return records.MarkRunStarted(ctx, tx, root.Key, root.Generation, root.Tree, stepClock, true)
	})
	seedPR(t, pool, own)
	markedAsTheUpgradeMarks(t, pool, root.Key, root.Generation)
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	heldForSinks(t, pool, engine, root.Key, "after the boot", "")
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "GitHub's merge of a's own pull request", apply("s5-held-take-a-merged", s5MergedOwn(own, "a")))
	if a, b := mergeTaskState(t, pool, root, "a"), mergeTaskState(t, pool, root, "b"); a != record.TaskDone || b != record.TaskWaiting {
		t.Fatalf("premise: after a's merge a stands %q and b %q, want a done at its merge and b waiting", a, b)
	}
	heldForSinks(t, pool, engine, root.Key, "after a's merge", "")
	return apply
}

// The take of a held task's merge (takeHeldTaskMerge) is a take of the task at its merge place, as
// every take is, so it keeps, in the same fact, the mark of the merge the task took on the generation
// (record.KeepTakenMerge, <issue>:<generation>:<task>:<repository>#<number>): a's witness that its
// work is on main, which the core reads as Task.TakenMerge.
//
// The fault it catches: a held take that keeps no mark (0 marks where 1 is wanted), under which the
// core never reads a's merge as taken.
func TestAHeldTaskMergeKeepsItsTakenMergeMark(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), noCheckEngine()
	root := stepRoot(t, pool, phase.Implementing)
	s5HeldTake(t, pool, engine, root)
	if n := s5TakenMerges(t, pool, root); n != 1 {
		t.Fatalf("%s holds %d taken merges after a's held take, want 1: a's", root.Key, n)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		merge, held, err := record.TakenMergeOf(t.Context(), tx, root.Key, root.Generation, "a")
		if err != nil {
			return err
		}
		if want := (record.TakenMerge{Repo: "sjawhar/legion", Number: 44}); !held || merge != want {
			t.Errorf("a's taken merge reads %+v (held %t), want %+v", merge, held, want)
		}
		return nil
	}); err != nil {
		t.Fatalf("read a's taken merge: %v", err)
	}
}

// An issue whose only take was a held task's (takeHeldTaskMerge) enters verifying once its last
// unfinished task is finished: a took its merge while the issue was held, then the owner gives
// version 2 of the plan, which holds a alone and drops b, waiting with no implementation work. The
// version ends the hold and asks the core's issue-final decision (afterVersion's recheckMerges),
// which reads a as done with its merge taken at its merge place (tookMergeAtMergePlace) and enters
// the issue into verifying once, with no second take, no merger and no second taken merge.
//
// Control: version 2 keeps b and changes only its text, so the issue still has unfinished work (b
// starts, its needs done) and does not verify.
//
// The fault it catches: a held take that keeps no taken-merge mark, under which the issue-final
// decision finds no task that took its merge, and the issue, every task of its plan finished, never
// enters verifying.
func TestAnIssueWhoseOnlyTakeWasAHeldTakeVerifiesOnceItsLastTaskIsDone(t *testing.T) {
	t.Parallel()
	aOnly := plan.Task{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}}}
	for _, tc := range []struct {
		name     string
		version  []plan.Task
		verifies bool
	}{
		{name: "drops b", version: []plan.Task{aOnly}, verifies: true},
		{name: "keeps b, its text changed", version: []plan.Task{aOnly, {ID: "b", Text: "Do b. Again.", Steps: []plan.Step{{Role: "implementer"}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			apply := s5HeldTake(t, pool, engine, root)
			s5NotVerifying(t, pool, root, "a's held take")
			mark := lastOutboxID(t, pool)
			mustTake(t, "version 2", apply("s5-held-take-version-2", laterVersion(t, root.Key, root.Generation, 2, tc.version...)))
			if want := len(tc.version) - 1; s5PlanTasks(t, pool, root, "b") != want {
				t.Fatalf("premise: version 2 left %d rows of b, want %d", s5PlanTasks(t, pool, root, "b"), want)
			}
			if issue := storedIssue(t, pool, root.Key); record.HeldFor(issue, record.HoldPlanSinks) {
				t.Fatalf("premise: after version 2 %s stands held for its plan's unrecorded needs, want the version to end that hold", root.Key)
			}
			if !tc.verifies {
				s5NotVerifying(t, pool, root, "version 2, while the issue still has unfinished work")
				return
			}
			s5VerifiesOnce(t, pool, root, mark, "version 2, which cancels the last unfinished task")
			if n := s5TakenMerges(t, pool, root); n != 1 {
				t.Fatalf("%s holds %d taken merges, want a's alone: the move into verifying takes no merge", root.Key, n)
			}
			for _, start := range supervisesSince(t, pool, root.Key, mark) {
				if start.Op == "start" && start.Role == claim.RoleMerger {
					t.Fatalf("the move into verifying started a merger: %+v; want none", start)
				}
			}
		})
	}
}
