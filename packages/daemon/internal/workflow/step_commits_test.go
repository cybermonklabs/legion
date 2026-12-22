package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// commitOf is the commit a record's field names, "" for none.
func commitOf(commit *string) string {
	if commit == nil {
		return ""
	}
	return *commit
}

// runRecords is the start and the end record of run starts of the step at place of LEGION-208's
// task a, generation 1, each nil where none was written.
func runRecords(t *testing.T, pool *pgxpool.Pool, place int, starts int64) (start, end *record.StepRecord) {
	t.Helper()
	id := StepID("LEGION-208", 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: place}, starts)
	for _, write := range stepWrites(t, pool, "LEGION-208") {
		if write.ID != id {
			continue
		}
		switch {
		case isStart(write):
			start = &write
		case isEnd(write):
			end = &write
		}
	}
	return start, end
}

// reviewEndCommit is the end commit of the record of the review step's first run, the task's third
// step; the test fails where no end was written.
func reviewEndCommit(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	_, end := runRecords(t, pool, 3, 1)
	if end == nil {
		t.Fatalf("LEGION-208's records hold no end of the review step's run")
	}
	return commitOf(end.EndCommit)
}

// reviewingRun is LEGION-208 on `implementer tester reviewer`, its pull request #42 open at head
// (stepRoot), its reviewer at work: the implementer's step and the tester's moved it there.
func reviewingRun(t *testing.T) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	firstStep(t, pool, engine, root.Key)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	return pool, engine
}

// A planner that starts before the issue has a pull request names no start commit: the daemon
// reads no branch head at a start, and the first implementation step opens the pull request. The
// control, kept: a step that starts while the pull request is open names its start commit, the
// pull request's head.
func TestAPlannerBeforeAnyPullRequestNamesNoStartCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-208", 1, "planner", "implementer", "reviewer")
	firstStep(t, pool, engine, "LEGION-208")

	start, _ := runRecords(t, pool, 1, 1)
	if start == nil || start.StartCommit != nil {
		t.Fatalf("the start of the planner's run = %+v, want one naming no start commit", start)
	}

	t.Run("a step that starts with an open pull request names its head", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "reviewer")
		firstStep(t, pool, returnEngine(), root.Key)
		start, _ := runRecords(t, pool, 1, 1)
		if start == nil || commitOf(start.StartCommit) != "head" {
			t.Fatalf("the start of the planner's run with pull request #42 open = %+v, want it at head", start)
		}
	})
}

func TestAReviewDecisionEndsItsStepAtTheReviewedCommit(t *testing.T) {
	t.Parallel()
	pushed := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch("LEGION-208"), Before: "head", HeadSHA: headTwo}

	t.Run("a completion of X cannot end the review after a push moves the head to Y", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewingRun(t)
		apply := applyFacts(t, pool, engine)
		mustTake(t, "the new head", apply("synchronize", pushed))
		report := reviewCompletion(t, pool, "LEGION-208", "head", "fail")
		if result := apply("stale-review", report); refusalCode(result) != "REVIEW_HEAD_MOVED" || !result.Unspent {
			t.Fatalf("completion at the former head = %+v, want REVIEW_HEAD_MOVED, unspent", result)
		}
		assertPhase(t, pool, phase.Reviewing)
		if row := reviewerRow(t, pool); row.Decision != nil || row.Completed() {
			t.Fatalf("the stale review wrote a decision or a completion: %+v", row)
		}
		if _, end := runRecords(t, pool, 3, 1); end != nil {
			t.Fatalf("the stale review ended the run: %+v", end)
		}
		report.Commit = headTwo
		mustTake(t, "review completion at the new head", apply("current-review", report))
		assertPhase(t, pool, phase.Implementing)
		if got := reviewEndCommit(t, pool); got != headTwo {
			t.Fatalf("the review step ends at %q, want %s, the commit its reviewer read", got, headTwo)
		}
	})

	t.Run("an approval ends the step at its own head", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewingRun(t)
		// The approval can advance as soon as the reviewer completes because the head is mergeable.
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch("LEGION-208"), HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		mustTake(t, "reviewer's approval", complete(t, pool, engine, "approve",
			reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
		if got := reviewEndCommit(t, pool); got != headOne {
			t.Fatalf("the review step ends at %q, want %s, its own head", got, headOne)
		}
	})

	t.Run("a stop of the review after a push ends it at the task's head", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewingRun(t)
		applyRefusingNothing(t, pool, engine, pushed, ownersStop(t, issueOf(t, pool, engine, "LEGION-208"), "a"))
		if got := reviewEndCommit(t, pool); got != headTwo {
			t.Fatalf("the stopped review step ends at %q, want %s, the task's head", got, headTwo)
		}
	})
}

// Every run names the commits of its steps: the end of a step names the commit its completion
// reports (EndCommit), and the start of the next the head of the task's open pull request
// (StartCommit). Its red is the commits written for no run: the end and the start then name none.
func TestARunNamesItsStepsCommits(t *testing.T) {
	t.Parallel()
	const ended = "3333333333333333333333333333333333333333"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	firstStep(t, pool, engine, root.Key)

	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, HandoffCommit: ended})

	_, end := runRecords(t, pool, 1, 1)
	if end == nil || commitOf(end.EndCommit) != ended {
		t.Fatalf("the end of the implementer's run = %+v, want it at %s, the commit its completion reports", end, ended)
	}
	start, _ := runRecords(t, pool, 2, 1)
	if start == nil || commitOf(start.StartCommit) != "head" {
		t.Fatalf("the start of the reviewer's run = %+v, want it at head, the pull request's head", start)
	}
}

// A step of a role the plan defines ends at the commit its completion reports, as a step of one
// of Legion's roles does (TestARunNamesItsStepsCommits), whatever the pull request's head is when
// the move ends it: the plan defines prober, of the type testing, and task a is `implementer
// prober`; a push moves the head from X to Y while the prober works, and the prober's pass at X
// ends its step at X, not at Y. Such a role runs its step in phase step, which names no role,
// so the end takes the completion's commit from the row of the role the step at the task's place
// names (Walk.endingRole).
func TestAStepOfARoleOfAPlanEndsAtTheCommitItsCompletionReports(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"prober": plan.TypeTesting}, "implementer", "prober")
	firstStep(t, pool, engine, root.Key)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))

	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), Before: "head", HeadSHA: headTwo})
	reportsAtEntry(t, pool, engine, "probe-1", root.Key, root.Generation, "prober", "pass", "head",
		roleEntryOf(t, pool, engine, root.Key, "prober").Entry.Entry)

	_, end := runRecords(t, pool, 2, 1)
	if end == nil {
		t.Fatalf("LEGION-208's records hold no end of the prober's run")
	}
	if got := commitOf(end.EndCommit); got != "head" {
		t.Fatalf("the prober's step ends at %q, want head, the commit its completion reports, not %s, the pull request's head", got, headTwo)
	}
}

// A merge ends the merge step at the merged head: the merge's move names no commit (closeMerged),
// so the end reads the task's head, the head of the pull request the issue's own merge merged (the
// child's #43 at head-43), in a live tree, where the move is a transition, and in a lingering one,
// where closeMerged names the end itself (nameMoveEnd). The controls, kept: the task has no head
// once its pull request closed without a merge or merged into another issue's branch, neither of
// which is the issue's merge (record.IssueMerged).
func TestAMergeEndsTheMergeStepAtTheMergedHead(t *testing.T) {
	t.Parallel()
	for _, lingering := range []bool{false, true} {
		name := "a merge in a live tree"
		if lingering {
			name = "a merge in a lingering tree"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			stepRoot(t, pool, phase.Reviewing)
			engine := stepEngine(nil)
			mergingChild(t, pool, engine)
			apply := applyFacts(t, pool, engine)
			if lingering {
				apply("root-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
					Status: "done", Title: "root", Rank: "U"})
			}
			apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, HeadSHA: "head-43", MergeSHA: "merge-43"})
			_, end := runOf(stepWrites(t, pool, "LEGION-209"), "merge", 0)
			if !isEnd(end) || commitOf(end.EndCommit) != "head-43" {
				t.Fatalf("the end of LEGION-209's merge step = %+v, want it at head-43, the merged head", end)
			}
		})
	}

	for _, tc := range []struct {
		name string
		pr   record.PullRequest
	}{
		{name: "a pull request closed without a merge", pr: record.PullRequest{State: record.PullRequestClosed}},
		{name: "a merge into another issue's branch", pr: record.PullRequest{State: record.PullRequestMerged, MergeSHA: "merge", MergedIntoIssueBase: true}},
	} {
		t.Run(tc.name+" leaves the task no head", func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			stepRoot(t, pool, phase.Merging)
			pr := tc.pr
			pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.HeadSHA, pr.Failing = "LEGION-208", "sjawhar/legion", 42, claim.IssueBranch("LEGION-208"), "head", []string{}
			seedPR(t, pool, pr)
			engine := stepEngine(nil)
			var head string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				own, err := engine.store.PullRequestRowOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
				head = headOf(own)
				return err
			})
			if head != "" {
				t.Fatalf("the task's head with %s = %q, want none", tc.name, head)
			}
		})
	}
}
