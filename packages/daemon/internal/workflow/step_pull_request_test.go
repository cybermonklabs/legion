package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// pullRequestOfWrite is the pull request a step record names as `repo#number`, "" for none.
func pullRequestOfWrite(write *record.StepRecord) string {
	if write == nil || write.StepPullRequest == nil {
		return ""
	}
	return prName(write.StepPullRequest.Repo, write.StepPullRequest.Number)
}

// replacePullRequest records LEGION-208's #42 closed and #43 open at headTwo on the issue's
// branch, as a pull request replaced while a run of the issue is open.
func replacePullRequest(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	branch := claim.IssueBranch("LEGION-208")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: branch, HeadSHA: "head", Failing: []string{}, Cancelled: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 43,
		Branch: branch, HeadSHA: headTwo, Failing: []string{}, Cancelled: []string{}})
}

// assertEndPairs fails unless run's start names no pull request and its end names #43 beside the
// end commit headTwo, #43's head: the pull request and the commit one read at the run's end gave.
func assertEndPairs(t *testing.T, run string, start, end *record.StepRecord) {
	t.Helper()
	if start == nil || end == nil {
		t.Fatalf("%s has start %+v and end %+v, want both", run, start, end)
	}
	if got := pullRequestOfWrite(start); got != "" {
		t.Errorf("the start of %s names %q, want none: only a run's end names its pull request", run, got)
	}
	if got, commit := pullRequestOfWrite(end), commitOf(end.EndCommit); got != "sjawhar/legion#43" || commit != headTwo {
		t.Errorf("the end of %s names %q at %q, want sjawhar/legion#43 at %s, its head", run, got, commit, headTwo)
	}
}

// Each run of a task names the pull request it worked on, on its end alone: LEGION-208's
// implementer ends its first run while #42 is the own pull request of the task's branch, so that
// end names #42 and its start names none. #42 then closes and #43 opens on the same branch while
// the reviewer works, the reviewer's request for changes sends the task back to its implementer,
// and the implementer's second run of the same step ends naming #43. The two runs of one task stay
// apart, which is what a reader of the records needs to tell which pull request each run worked on.
func TestEachRunOfATaskNamesItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingRun(t)
	replacePullRequest(t, pool)
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 43, ID: 1,
		State: "changes_requested", CommitID: headTwo, HeadSHA: headTwo, Author: "a-writer", AuthorCanWrite: true,
		Body: "Rename the widget."})
	if got := issueOf(t, pool, engine, "LEGION-208").Phase; got != phase.Implementing {
		t.Fatalf("after the request for changes LEGION-208 stands in %s, want implementing", got)
	}
	move(t, pool, engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

	for _, run := range []struct {
		starts int64
		want   string
	}{{1, "sjawhar/legion#42"}, {2, "sjawhar/legion#43"}} {
		start, end := runRecords(t, pool, 1, run.starts)
		if start == nil || end == nil {
			t.Fatalf("the implementer's run %d has start %+v and end %+v, want both", run.starts, start, end)
		}
		if got := pullRequestOfWrite(start); got != "" {
			t.Errorf("the start of the implementer's run %d names %q, want none: only a run's end names its pull request", run.starts, got)
		}
		if got := pullRequestOfWrite(end); got != run.want {
			t.Errorf("the end of the implementer's run %d names %q, want %s", run.starts, got, run.want)
		}
	}
}

// A run that names no pull request publishes none: a planner that ends before the issue has a
// pull request names none on its end. The control, kept: the same planner ended while #42 is open
// names #42 on its end.
func TestARunWithNoPullRequestNamesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-208", 1, "planner", "implementer", "reviewer")
	firstStep(t, pool, engine, "LEGION-208")
	move(t, pool, engine, "LEGION-208", TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})

	start, end := runRecords(t, pool, 1, 1)
	if start == nil || end == nil || start.StepPullRequest != nil || end.StepPullRequest != nil {
		t.Fatalf("the planner's run before any pull request has start %+v and end %+v, want both naming no pull request", start, end)
	}

	t.Run("a planner that ends with #42 open names it", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "reviewer")
		engine := returnEngine()
		firstStep(t, pool, engine, root.Key)
		move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
		_, end := runRecords(t, pool, 1, 1)
		if got := pullRequestOfWrite(end); got != "sjawhar/legion#42" {
			t.Fatalf("the end of the planner's run with #42 open = %+v names %q, want sjawhar/legion#42", end, got)
		}
	})
}

// The end of a run names the pull request whose head it read as its end commit, whatever the run
// was given or named when it started. LEGION-208's reviewer starts while #42 is the branch's own
// pull request and the one its task names; #42 then closes and #43 opens on the same branch, and
// the reviewer's request for changes on #43, which read headTwo, ends the run at headTwo. Its end
// names #43 beside that commit, and its start names none, in each of three cases: nothing else
// moves (the run's given selection still names #42), a restart gives the run the task again with
// the fresh selection #43 (GiveRunTask), and the generation's clear drops the selection
// (given_pull_known false). The owner's acceptance, a start that raises no entry and so names no
// given selection, ends the same way: it starts while #42 is open, #43 replaces it, and the
// sign-off ends its run at #43's head naming #43.
func TestTheEndNamesThePullRequestItsEndCommitWasReadFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(tx pgx.Tx, run record.Run) error
	}{
		{name: "the run's selection still names the first", change: func(pgx.Tx, record.Run) error { return nil }},
		{name: "a restart gives the run the fresh selection", change: func(tx pgx.Tx, run record.Run) error {
			return record.NewStore().GiveRunTask(t.Context(), tx, run.Ref, "retry",
				record.PullRequestSnapshot{Known: true, Repo: "sjawhar/legion", Number: 43})
		}},
		{name: "the generation's clear drops the selection", change: func(tx pgx.Tx, run record.Run) error {
			_, err := tx.Exec(t.Context(), `update step_starts set given_pull_known = false, given_pull_repo = '', given_pull_number = 0
				where issue = 'LEGION-208' and task = 'a' and kind = 'step' and place = 3 and starts = $1`, run.Ref.Starts())
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := reviewingRun(t)
			replacePullRequest(t, pool)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				run, ran, err := record.NewStore().LatestRun(t.Context(), tx, "LEGION-208", record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 3})
				if err != nil || !ran {
					return fmt.Errorf("the reviewer's run: found %t, %v", ran, err)
				}
				return tc.change(tx, run)
			})
			applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 43, ID: 1,
				State: "changes_requested", CommitID: headTwo, HeadSHA: headTwo, Author: "a-writer", AuthorCanWrite: true,
				Body: "Rename the widget."})
			start, end := runRecords(t, pool, 3, 1)
			assertEndPairs(t, "the reviewer's run", start, end)
		})
	}

	t.Run("the owner's acceptance", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner")
		firstStep(t, pool, engine, root.Key)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		replacePullRequest(t, pool)
		applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, root.Key))
		start, end := runRecords(t, pool, 2, 1)
		assertEndPairs(t, "the owner's acceptance run", start, end)
	})
}

func TestADeferredApprovalEndsOnThePullRequestItReviewed(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingRun(t)
	const repo = "sjawhar/legion"
	branch := claim.IssueBranch("LEGION-208")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: repo, Number: 42,
		Branch: branch, HeadSHA: headOne, Failing: []string{}, Cancelled: []string{}})
	applyRefusingNothing(t, pool, engine, personApprovalAt(headOne, stepClock))
	if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne {
		t.Fatalf("the saved decision = %+v, want the approval of #42 at %s", got, headOne)
	}
	if _, end := runRecords(t, pool, 3, 1); end != nil {
		t.Fatal("the person's approval ended the review before the reviewer completed")
	}

	// A replacement pull request can have the same head. The commit alone does not identify it.
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestClosed{Repo: repo, Number: 42, HeadSHA: headOne},
		intake.PullRequestOpened{Repo: repo, Number: 43, Branch: branch, Base: "main", HeadSHA: headOne},
		intake.PullRequestMergeability{Repo: repo, Number: 43, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		run, found, err := record.NewStore().LatestRun(t.Context(), tx, "LEGION-208", record.StepPlace{Task: "a", Kind: "step", Place: 3})
		if err != nil || !found || !run.PullRequest.Names(repo, 43) {
			return fmt.Errorf("the reviewer's open run names %+v, want #43 (found=%t, err=%v)", run.PullRequest, found, err)
		}
		return nil
	})
	applyRefusingNothing(t, pool, engine, reviewerCompletesAt(headOne))
	start, end := runRecords(t, pool, 3, 1)
	if start == nil || start.StepPullRequest != nil || end == nil {
		t.Fatalf("the reviewer's start %+v and end %+v, want a start without a pull request and an end", start, end)
	}
	if got, commit := pullRequestOfWrite(end), commitOf(end.EndCommit); got != repo+"#42" || commit != headOne {
		t.Fatalf("the reviewer's end names %q at %q, want %s#42 at %s", got, commit, repo, headOne)
	}
}

// A new review on the replacement names the replacement, in whatever words it is given (#11049): a
// review decision names the pull request its review was given on. A person approves LEGION-208's #42
// at headOne, and #43 replaces #42 at the same head; the same person then approves #43 in the same
// words, which is a new review on GitHub. The decision names #43, and the reviewer's completion ends
// its run at headOne naming #43. The record keeps a saved decision's pull request only for the
// decision of the same review (its Review and Entry), and a review with another id is another
// decision, however it reads. The control is TestADeferredApprovalEndsOnThePullRequestItReviewed:
// with no new review, the decision kept still names #42.
func TestANewReviewOnTheReplacementNamesTheReplacement(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingRun(t)
	const repo = "sjawhar/legion"
	branch := claim.IssueBranch("LEGION-208")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: repo, Number: 42,
		Branch: branch, HeadSHA: headOne, Failing: []string{}, Cancelled: []string{}})
	first := personApprovalAt(headOne, stepClock)
	applyRefusingNothing(t, pool, engine, first,
		intake.PullRequestClosed{Repo: repo, Number: 42, HeadSHA: headOne},
		intake.PullRequestOpened{Repo: repo, Number: 43, Branch: branch, Base: "main", HeadSHA: headOne},
		intake.PullRequestMergeability{Repo: repo, Number: 43, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if got := reviewerDecision(t, pool); got == nil || got.PullRequest == nil || *got.PullRequest != (record.StepPullRequest{Repo: repo, Number: 42}) {
		t.Fatalf("the decision after the replacement = %+v, want the approval of #42 kept, naming #42", got)
	}
	again := first
	again.Number, again.ID, again.SubmittedAt = 43, 2, stepClock.Add(time.Minute)
	applyRefusingNothing(t, pool, engine, again)
	if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne || got.Review != 2 ||
		got.PullRequest == nil || *got.PullRequest != (record.StepPullRequest{Repo: repo, Number: 43}) {
		t.Fatalf("the decision after the approval of #43 = %+v, want review 2's approval at %s naming %s#43", got, headOne, repo)
	}
	applyRefusingNothing(t, pool, engine, reviewerCompletesAt(headOne))
	_, end := runRecords(t, pool, 3, 1)
	if end == nil {
		t.Fatal("the reviewer's completion ended no run")
	}
	if got, commit := pullRequestOfWrite(end), commitOf(end.EndCommit); got != repo+"#43" || commit != headOne {
		t.Fatalf("the reviewer's end names %q at %q, want %s#43 at %s", got, commit, repo, headOne)
	}
}

// A rejection on the replacement that ends the review in the apply that decides it names the
// replacement (#11049): the end of a step a review decision ended names the pull request of the
// decision that apply wrote. A person approves LEGION-208's #42 at headOne, and #43 replaces #42 at
// the same head, so the reviewer's row, as the next apply loads it, still holds the approval of #42
// at headOne. The same person then requests changes on #43 at headOne, which is review 2: the
// workflow core writes its decision, sends the task back to its implementer and ends the reviewer's
// run, all in that apply. The run's end names #43 at headOne. The control is
// TestAReviewReturnedToItsOwnPlaceKeepsTheDecisionPullRequest: where the apply that ends the step
// clears the decision, the end names the pull request of the decision the load read.
func TestARejectionOnTheReplacementEndsTheReviewOnTheReplacement(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingRun(t)
	const repo = "sjawhar/legion"
	branch := claim.IssueBranch("LEGION-208")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: repo, Number: 42,
		Branch: branch, HeadSHA: headOne, Failing: []string{}, Cancelled: []string{}})
	first := personApprovalAt(headOne, stepClock)
	applyRefusingNothing(t, pool, engine, first,
		intake.PullRequestClosed{Repo: repo, Number: 42, HeadSHA: headOne},
		intake.PullRequestOpened{Repo: repo, Number: 43, Branch: branch, Base: "main", HeadSHA: headOne},
		intake.PullRequestMergeability{Repo: repo, Number: 43, Base: "main", HeadSHA: headOne,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	if got := reviewerDecision(t, pool); got == nil || got.State != "approved" || got.Head != headOne || got.PullRequest == nil ||
		*got.PullRequest != (record.StepPullRequest{Repo: repo, Number: 42}) {
		t.Fatalf("the decision after the replacement = %+v, want the approval of #42 at %s kept: the case's premise", got, headOne)
	}
	if _, end := runRecords(t, pool, 3, 1); end != nil {
		t.Fatalf("the reviewer's run ended %+v before the rejection, want it open: the case's premise", end)
	}
	rejection := first
	rejection.Number, rejection.ID, rejection.State, rejection.Body = 43, 2, "changes_requested", "Rename the widget."
	rejection.SubmittedAt = stepClock.Add(time.Minute)
	applyRefusingNothing(t, pool, engine, rejection)
	if got := issueOf(t, pool, engine, "LEGION-208").Phase; got != phase.Implementing {
		t.Fatalf("after the rejection LEGION-208 stands in %s, want implementing: the rejection ends the review in its apply", got)
	}
	_, end := runRecords(t, pool, 3, 1)
	if end == nil {
		t.Fatal("the rejection ended no run of the reviewer's")
	}
	if got, commit := pullRequestOfWrite(end), commitOf(end.EndCommit); got != repo+"#43" || commit != headOne {
		t.Fatalf("the reviewer's end names %q at %q, want %s#43 at %s, the pull request of the rejection that ended it", got, commit, repo, headOne)
	}
}

func TestAReviewReturnedToItsOwnPlaceKeepsTheDecisionPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	const repo = "sjawhar/legion"
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"b"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)})
	branch := claim.IssueBranch(root.Key)
	seedTaskBranch(t, pool, root.Key, "a", branch)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: 42,
		Branch: branch, HeadSHA: headOne, Failing: []string{}, Cancelled: []string{}})
	place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}
	run := seedRunAt(t, pool, root.Key, root.Generation, place, reviewClaim, record.RunEntry{Entry: 1, Task: "Review #42."}, stepClock, true)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, StepTask: "a", StepPlace: 1, Role: claim.RoleReviewer, Claim: reviewClaim,
		Decision: &record.ReviewDecision{State: "changes_requested", Head: headOne,
			PullRequest: &record.StepPullRequest{Repo: repo, Number: 42}}})

	applyRefusingNothing(t, pool, engine,
		intake.PullRequestClosed{Repo: repo, Number: 42, HeadSHA: headOne},
		intake.PullRequestOpened{Repo: repo, Number: 43, Branch: branch, Base: "main", HeadSHA: headTwo})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		current, found, err := record.NewStore().Run(t.Context(), tx, run.Ref)
		if err != nil || !found || !current.PullRequest.Names(repo, 43) {
			return fmt.Errorf("the reviewer's open run names %+v, want #43 (found=%t, err=%v)", current.PullRequest, found, err)
		}
		return nil
	})

	completion := reviewerCompletesAt(headOne)
	completion.Task, completion.Verdict = "a", "fail"
	applyRefusingNothing(t, pool, engine, completion)
	_, end := runRecords(t, pool, 1, run.Ref.Starts())
	if end == nil || end.ReturnedTo == nil || *end.ReturnedTo != 1 {
		t.Fatalf("the reviewer's end = %+v, want a return to its own place", end)
	}
	if got, commit := pullRequestOfWrite(end), commitOf(end.EndCommit); got != repo+"#42" || commit != headOne {
		t.Fatalf("the reviewer's end names %q at %q, want %s#42 at %s", got, commit, repo, headOne)
	}
}
