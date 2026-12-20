package workflow

import (
	"testing"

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

// Each run of a task names the pull request it worked on, on every write of it: LEGION-208's
// implementer runs while #42 is the own pull request of the task's branch, so the start and the
// end of that run name #42. #42 then closes and #43 opens on the same branch while the reviewer
// works, and the reviewer's request for changes sends the task back to its implementer: that second
// run of the same step names #43, and the first run's records still name #42. The two runs of one
// task stay apart, which is what a reader of the records needs to tell which pull request each run
// worked on.
func TestEachRunOfATaskNamesItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	pool, engine := reviewingRun(t)
	branch := claim.IssueBranch("LEGION-208")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: branch, HeadSHA: "head", Failing: []string{}, Cancelled: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 43,
		Branch: branch, HeadSHA: headTwo, Failing: []string{}, Cancelled: []string{}})
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 43, ID: 1,
		State: "changes_requested", CommitID: headTwo, HeadSHA: headTwo, Author: "a-writer", AuthorCanWrite: true,
		Body: "Rename the widget."})
	if got := issueOf(t, pool, engine, "LEGION-208").Phase; got != phase.Implementing {
		t.Fatalf("after the request for changes LEGION-208 stands in %s, want implementing", got)
	}

	firstStart, firstEnd := runRecords(t, pool, 1, 1)
	if firstStart == nil || firstEnd == nil {
		t.Fatalf("the implementer's first run has start %+v and end %+v, want both", firstStart, firstEnd)
	}
	for name, write := range map[string]*record.StepRecord{"start": firstStart, "end": firstEnd} {
		if got := pullRequestOfWrite(write); got != "sjawhar/legion#42" {
			t.Errorf("the %s of the implementer's first run names %q, want sjawhar/legion#42", name, got)
		}
	}
	secondStart, _ := runRecords(t, pool, 1, 2)
	if got := pullRequestOfWrite(secondStart); got != "sjawhar/legion#43" {
		t.Fatalf("the start of the implementer's second run = %+v names %q, want sjawhar/legion#43", secondStart, got)
	}
}

// A run that names no pull request publishes none: a planner that starts before the issue has a
// pull request names none on its start, and its record carries neither `repo` nor `pull_request`.
// The control, kept: the same planner started while #42 is open names #42.
func TestARunWithNoPullRequestNamesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-208", 1, "planner", "implementer", "reviewer")
	firstStep(t, pool, engine, "LEGION-208")

	start, _ := runRecords(t, pool, 1, 1)
	if start == nil || start.StepPullRequest != nil {
		t.Fatalf("the start of the planner's run before any pull request = %+v, want one naming no pull request", start)
	}

	t.Run("a planner that starts with #42 open names it", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "reviewer")
		firstStep(t, pool, returnEngine(), root.Key)
		start, _ := runRecords(t, pool, 1, 1)
		if got := pullRequestOfWrite(start); got != "sjawhar/legion#42" {
			t.Fatalf("the start of the planner's run with #42 open = %+v names %q, want sjawhar/legion#42", start, got)
		}
	})
}
