package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

	start, end := runRecords(t, r, record.PlaceStep, 3, 1)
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

	start, end := runRecords(t, r, record.PlaceStep, 1, 2)
	if start == nil || commitOf(start.StartCommit) != fixHead || commitOf(start.FixCheck) != "k-ci" {
		t.Fatalf("the start of the fix's run = %+v, want it at %s for check k-ci", start, fixHead)
	}
	if end == nil || commitOf(end.EndCommit) != headTwo {
		t.Fatalf("the end of the fix's run = %+v, want it at %s", end, headTwo)
	}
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
	r := &fixRig{t: t, pool: pool, engine: engine}

	start, _ := runRecords(t, r, record.PlaceStep, 1, 1)
	if start == nil || start.StartCommit != nil {
		t.Fatalf("the start of the planner's run = %+v, want one naming no start commit", start)
	}

	t.Run("a step that starts with an open pull request names its head", func(t *testing.T) {
		r := newFixRig(t, returnEngine(), []string{"planner", "implementer", "reviewer"})
		start, _ := runRecords(t, r, record.PlaceStep, 1, 1)
		if start == nil || commitOf(start.StartCommit) != fixHead {
			t.Fatalf("the start of the planner's run with pull request #42 open = %+v, want it at %s", start, fixHead)
		}
	})
}

// A review step that a review decision ends ends at the commit the review read, the head its
// Legion footer names, whatever the pull request's head is then: beside a fix that pushed Y, the
// reviewer's approval of X and its request for changes at X each end the review step at X, before
// the reviewer's completion names any commit. The controls, kept: a review step with no fix that
// an approval of its own head ends keeps that head; and a stop of the review step beside the fix,
// which no review decided and no completion reported, ends it at the task's head, Y.
func TestAReviewDecisionEndsItsStepAtTheReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"approved", "changes_requested"} {
		t.Run(state+" beside a fix that pushed Y", func(t *testing.T) {
			r := besideTheFix(t)
			r.pushed(headTwo)
			r.reviewOf(1, state, fixHead)
			if got := r.reviewEndCommit(); got != fixHead {
				t.Fatalf("the review step ends at %q, want %s, the commit its review read", got, fixHead)
			}
		})
	}

	t.Run("an approval with no fix ends the step at its own head", func(t *testing.T) {
		r := reviewing(t)
		seedClaimSession(t, r.pool, reviewClaim, "ses-reviewer")
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42,
			Branch: "legion/LEGION-208", HeadSHA: fixHead, Failing: []string{}, Cancelled: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		r.reviewOf(1, "approved", fixHead)
		if got := r.reviewEndCommit(); got != fixHead {
			t.Fatalf("the review step ends at %q, want %s, its own head", got, fixHead)
		}
	})

	t.Run("a stop of the review beside the fix ends it at the task's head", func(t *testing.T) {
		r := besideTheFix(t)
		assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "running", "k-ci")})
		r.pushed(headTwo)
		r.stop()
		if got := r.reviewEndCommit(); got != headTwo {
			t.Fatalf("the stopped review step ends at %q, want %s, the task's head", got, headTwo)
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
		t.Fatalf("write the run as one that takes no fix: %v", err)
	}
	r := &fixRig{t: t, pool: pool, engine: engine}

	move(t, pool, engine, root.Key, TriggerImplementationReady, "", record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, HandoffCommit: ended})

	_, end := runRecords(t, r, record.PlaceStep, 1, 1)
	if end == nil || commitOf(end.EndCommit) != ended {
		t.Fatalf("the end of the implementer's run = %+v, want it at %s, the commit its completion reports", end, ended)
	}
	start, _ := runRecords(t, r, record.PlaceStep, 2, 1)
	if start == nil || commitOf(start.StartCommit) != "head" {
		t.Fatalf("the start of the reviewer's run = %+v, want it at head, the pull request's head", start)
	}
}
