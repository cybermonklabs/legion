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

// A review step that a review decision ends ends at the commit the review read, whatever the pull
// request's head is then: a person's request for changes that read X, delivered after a push moved
// the head to Y, ends the review step at X, before the reviewer's completion names any commit. The
// controls, kept: a review step that the review App's approval of its own head ends keeps that
// head; and a stop of the review step after that push, which no review decided and no completion
// reported, ends it at the task's head, Y.
func TestAReviewDecisionEndsItsStepAtTheReviewedCommit(t *testing.T) {
	t.Parallel()
	pushed := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch("LEGION-208"), Before: "head", HeadSHA: headTwo}

	t.Run("a request for changes that read X after a push moved the head to Y", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewingRun(t)
		applyRefusingNothing(t, pool, engine, pushed, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1,
			State: "changes_requested", CommitID: "head", HeadSHA: headTwo, Author: "a-writer", AuthorCanWrite: true,
			Body: "Rename the widget."})
		if got := issueOf(t, pool, engine, "LEGION-208").Phase; got != phase.Implementing {
			t.Fatalf("after the request for changes LEGION-208 stands in %s, want implementing: no review decided the round", got)
		}
		if got := reviewEndCommit(t, pool); got != "head" {
			t.Fatalf("the review step ends at %q, want head, the commit its review read", got)
		}
	})

	t.Run("an approval ends the step at its own head", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewingRun(t)
		seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
		// GitHub reads the head, headOne, clean and mergeable, so the approval ends the round with no
		// wait on the merge state; the review App's footer names that head, which it must name as a
		// commit.
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
			Branch: claim.IssueBranch("LEGION-208"), HeadSHA: headOne, Failing: []string{}, Cancelled: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved",
			CommitID: headOne, HeadSHA: headOne, Author: testReviewApp, Body: roundReviewBody(t, pool, "ses-reviewer", "ship it", headOne)})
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

// A review that runs beside a fix starts at X and ends at X: the fix pushed Y while the review
// ran, and the reviewer's completion reports X, the head its review read, so the record of the
// review's run names X at both ends.
func TestAReviewBesideAFixStartsAndEndsAtX(t *testing.T) {
	t.Parallel()
	r := startedFix(t, intake.FixJobRead{Name: "unit", URL: fixPage})
	assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "running", "k-ci")})
	r.pushed(headTwo)
	r.apply("fix-done", fixCompletion(headTwo))
	r.move(TriggerReviewApproved, "", record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: fixHead, HandoffRecord: reviewRecord})
	start, end := runRecords(t, r.pool, 3, 1)
	if start == nil || commitOf(start.StartCommit) != fixHead {
		t.Fatalf("the start of the review's run = %+v, want it at %s", start, fixHead)
	}
	if end == nil || commitOf(end.EndCommit) != fixHead {
		t.Fatalf("the end of the review's run = %+v, want it at %s", end, fixHead)
	}
}

// The fix's run records X to Y: it starts at the head its check failed at and ends at the commit
// its completion reports, and its start names its check.
func TestTheFixRecordsXToY(t *testing.T) {
	t.Parallel()
	r := startedFix(t, intake.FixJobRead{Name: "unit", URL: fixPage})
	r.pushed(headTwo)
	r.apply("fix-done", fixCompletion(headTwo))
	start, end := runRecords(t, r.pool, 1, 2)
	if start == nil || commitOf(start.StartCommit) != fixHead || commitOf(start.FixCheck) != "k-ci" {
		t.Fatalf("the start of the fix's run = %+v, want it at %s for check k-ci", start, fixHead)
	}
	if end == nil || commitOf(end.EndCommit) != headTwo {
		t.Fatalf("the end of the fix's run = %+v, want it at %s", end, headTwo)
	}
}

// A review step that a review decision ends ends at the commit the review read, the head its
// Legion footer names, whatever the pull request's head is then: beside a fix that pushed Y, the
// reviewer's approval of X and its request for changes at X each end the review step at X, before
// the reviewer's completion names any commit. The controls, kept: a review step with no fix that
// an approval of its own head ends keeps that head; and a stop of the review step beside the fix,
// which no review decided and no completion reported, ends it at the task's head, Y.
func TestAReviewDecisionBesideAFixEndsAtTheReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"approved", "changes_requested"} {
		t.Run(state, func(t *testing.T) {
			r := besideTheFix(t)
			r.pushed(headTwo)
			r.reviewOf(1, state, fixHead)
			if got := r.reviewEndCommit(); got != fixHead {
				t.Fatalf("the review step ends at %q, want %s", got, fixHead)
			}
		})
	}
	t.Run("a stop records the task head", func(t *testing.T) {
		r := besideTheFix(t)
		assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "running", "k-ci")})
		r.pushed(headTwo)
		r.stop()
		if got := r.reviewEndCommit(); got != headTwo {
			t.Fatalf("the stopped review step ends at %q, want %s", got, headTwo)
		}
	})
}

// A run that takes no fix names the commits of its steps as a run that takes one does: the end of
// a step names the commit its completion reports (EndCommit), and the start of the next the head of
// the task's open pull request (StartCommit). The first step of a run marks it (takeFirstPlan), so
// the test writes the mark false after it, as a run the release before started reads. Its red is
// the commits written only for a run that takes a fix: the end and the start then name none.
func TestARunThatTakesNoFixNamesItsStepsCommits(t *testing.T) {
	t.Parallel()
	const ended = "3333333333333333333333333333333333333333"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	firstStep(t, pool, engine, root.Key)
	if _, err := pool.Exec(t.Context(), `update plan_tasks set fixes_ci = false where issue = $1`, root.Key); err != nil {
		t.Fatal(err)
	}
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, HandoffCommit: ended})
	_, end := runRecords(t, pool, 1, 1)
	if end == nil || commitOf(end.EndCommit) != ended {
		t.Fatalf("the implementer's end = %+v, want %s", end, ended)
	}
	start, _ := runRecords(t, pool, 2, 1)
	if start == nil || commitOf(start.StartCommit) != "head" {
		t.Fatalf("the reviewer's start = %+v, want head", start)
	}
}
