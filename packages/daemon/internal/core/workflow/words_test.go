package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The completion route answers these refusals before the fact, so a worker reads the same words from
// the route and from Step.
func TestTheRoutesRefusalsReadTheSameWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, got, want string
	}{
		{"a report of no step of the plan",
			noStepOfPlanWords(Tester, issueKey),
			intake.NoStepOfPlan(claim.RoleTester, issueKey).Message},
		{"another claim's report on the step",
			notTheStepsWorkerWords("LEG-7/tester-2", Tester, issueKey, cTester),
			intake.StepWorkerFence(issueKey, claim.RoleTester, "LEG-7/tester-2", cTester).Message},
		{"a retro's completion with no rating",
			ratingRequiredWords(completionOfWords(Retro, issueKey)),
			intake.PlanRatingRequired("this completion of phase retro of LEG-7").Message},
		{"a rating on another completion",
			ratingUnexpectedWords(completionOfWords(Testing, issueKey)),
			intake.PlanRatingUnexpected("this completion of phase testing of LEG-7").Message},
		{"a returnTo below 1",
			invalidReturnToWords(-1),
			intake.InvalidReturnTo(-1).Message},
	} {
		if c.got != c.want {
			t.Errorf("%s: Step's words\n%q\nthe route's\n%q", c.name, c.got, c.want)
		}
	}
}

// The refusal of a completion at another head than its pull request's merge names a route that
// works: no route of the daemon stops one task (the stop_task route is removed), so the words name
// none. After a merge to main the architect adds a new task for the missing work, and the
// implementer completes the task at the merged head. Its fault is the old words, which named
// stop_task.
func TestTheMergedAtAnotherHeadWordsNameNoRemovedRoute(t *testing.T) {
	t.Parallel()
	toMain := mergedAtAnotherHeadWords("a", "h2", PullRequest{Repo: "o/r", Number: 42, State: PullRequestMerged, Head: "h7"})
	if strings.Contains(toMain, "stop_task") {
		t.Errorf("the words of a merge to main at another head name the removed route stop_task:\n%q", toMain)
	}
	const route = "otherwise tell your architect what h7 lacks: it adds a new task for that work in a later plan version, and you complete task a again with a report whose head is h7."
	if !strings.HasSuffix(toMain, route) {
		t.Errorf("the words of a merge to main at another head =\n%q\nwant them to end with the route that works:\n%q", toMain, route)
	}
}

func TestThePhaseAndRoleWordsAreTheDaemons(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		core Phase
		want phase.Phase
	}{
		{Admitted, phase.Admitted}, {Planning, phase.Planning}, {Implementing, phase.Implementing},
		{Testing, phase.Testing}, {Reviewing, phase.Reviewing}, {StepPhase, phase.Step}, {Accepting, phase.Accepting},
		{Retro, phase.Retro}, {Merging, phase.Merging}, {Verifying, phase.Verifying}, {Done, phase.Done}, {Held, phase.Held},
	} {
		if string(c.core) != string(c.want) {
			t.Errorf("phase %q is spelled %q by internal/phase", c.core, c.want)
		}
	}
	for _, c := range []struct {
		core string
		want claim.Role
	}{
		{Architect, claim.RoleArchitect}, {Planner, claim.RolePlanner}, {Implementer, claim.RoleImplementer},
		{Tester, claim.RoleTester}, {Reviewer, claim.RoleReviewer}, {Merger, claim.RoleMerger},
	} {
		if c.core != string(c.want) {
			t.Errorf("role %q is spelled %q by internal/claim", c.core, c.want)
		}
	}
	for _, p := range phase.All {
		word, writer, _ := phase.Handoff(p)
		gotWord, gotWriter := handoffOf(Phase(p))
		if gotWord != word || gotWriter != string(writer) {
			t.Errorf("phase %s ends with the record %q by %q here, and %q by %q in internal/phase", p, gotWord, gotWriter, word, writer)
		}
	}
}

// Under `review_on_github: comment` (PullRequest.CommentReviews) no review of the review App decides
// a round, so each round a completion finds stuck names the reviewer's verdict at its completion as
// what ends it: no decision, the reviewer's approval of an earlier head, and a person's approval of
// the head the reviewer did not complete at. Control: at approve, none names the verdict.
func TestARoundStuckUnderCommentReviewsNamesTheVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		d     ReviewDecision
		cause stuckCause
		names string
	}{
		{"no decision", ReviewDecision{}, stuckUndecided, commentReviewsDecideNothing},
		{"the reviewer's approval of an earlier head", ReviewDecision{State: DecisionApproved, Head: "h1"}, stuckApprovedOtherCode, verdictEnds("h2")},
		{"a person's approval of the head the reviewer did not complete at", ReviewDecision{State: DecisionApproved, Head: "h2", Person: true},
			stuckApprovedOtherCode, verdictEnds("h2")},
	} {
		for _, comment := range []bool{true, false} {
			pr := PullRequest{State: PullRequestOpen, Repo: "o/r", Number: 9, Head: "h2", CommentReviews: comment}
			r := pullRound(100, Row{Commit: "h1"}, tc.d, &pr, true)
			if r.outcome != roundStuck || r.cause != tc.cause {
				t.Fatalf("%s, comment reviews %t: the round is %+v, want it stuck with cause %d", tc.name, comment, r, tc.cause)
			}
			if named := strings.Contains(r.reason, tc.names); named != comment {
				t.Errorf("%s, comment reviews %t: the words name %q: %t, want %t: %q", tc.name, comment, tc.names, named, comment, r.reason)
			}
		}
	}
}
