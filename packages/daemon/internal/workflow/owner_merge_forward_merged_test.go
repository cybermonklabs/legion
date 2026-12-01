package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The end of a merge forward asked of the owner tells the owner's step that waited for it again
// where the pull request ends the ask and the issue stays at that step: its close unmerged, and
// its merge, which moves no issue that does not stand in merging. On `implementer:owner
// reviewer:owner` at step 2, with the ask open, the owner was told to end the step by no
// complete_step until the daemon tells it again (record.OwnersStepWaits). Each end drops the
// owner-step of step 2's run still queued and queues one in its place, whose task says that the
// merge forward ended without landing, the state the pull request is in, and the head the step
// goes on at, and the issue stands at step 2 as it stood. A merge at a head the merge forward's push
// moved the pull request to, whose synchronize the daemon never read, tells the step to go on at
// that head, the merged code, and names it as the landed head.
//
// The controls: the merge at a moved head told to go on at the head the ask waited at fails the
// last row; an end by the merge that tells nothing (tellWaitingStepAgain answering at once for a
// merged pull request) leaves the owner-step of the step's start as the last one, which names no
// end of the ask.
func TestAMergeForwardThatEndsWithItsPullRequestTellsTheOwnersWaitingStepAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		end   intake.Fact
		state record.PullRequestState
		// at is the head the step is told to go on at, the head the ask waited at where "".
		at string
	}{
		{name: "closed unmerged", end: intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42}, state: record.PullRequestClosed},
		{name: "merged", end: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}, state: record.PullRequestMerged},
		{name: "merged at the head the merge pushed", end: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: "head-forward"},
			state: record.PullRequestMerged, at: "head-forward"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, issue := askedAtReview(t, "implementer:owner", "reviewer:owner")
			pr := recordedPR(t, pool, issue.Key)
			if !record.OwnersMergeForward(issue, &pr) {
				t.Fatalf("%s holds no open ask of its owner in %+v: this case proves nothing", issue.Key, pr.MergeForward)
			}
			asked := *pr.MergeForward
			if before := stepTwosOwnerSteps(t, ownerSteps(t, pool, issue.Key)); len(before) != 1 || strings.Contains(before[0].Reason, "ended without landing") {
				t.Fatalf("the owner-steps of step 2 before the end = %+v, want the one its start queued: this case proves nothing", before)
			}

			applyRefusingNothing(t, pool, engine, tc.end)
			if after := recordedPR(t, pool, issue.Key); after.State != tc.state || after.MergeForward == nil {
				t.Fatalf("the end left the pull request %s with the ask %+v, want it %s with its ask kept: this case proves nothing", after.State, after.MergeForward, tc.state)
			}
			assertWalksAt(t, pool, engine, issue.Key, phase.Reviewing, stepPlace(2))
			told := stepTwosOwnerSteps(t, ownerSteps(t, pool, issue.Key))
			if len(told) != 1 {
				t.Fatalf("the owner-steps of step 2 after the end = %+v, want one: the one that tells the step again, in place of its start's", told)
			}
			again := told[0]
			if again.Role != claim.RoleReviewer || again.Phase != phase.Reviewing {
				t.Fatalf("the owner-step told again = %+v, want the reviewer's step at reviewing", again)
			}
			wants := []string{
				"the merge of " + asked.Base + " forward onto head " + asked.Head + " of pull request sjawhar/legion#42 ended without landing",
				"pull request #42 is " + string(tc.state),
				"it goes on now at head " + asked.Head,
			}
			if tc.at != "" {
				wants = []string{"it goes on now at head " + tc.at, "name head " + tc.at + " as the commit you read"}
			}
			for _, want := range wants {
				if !strings.Contains(again.Reason, want) {
					t.Fatalf("the owner-step told again reads %q, want it to hold %q", again.Reason, want)
				}
			}
		})
	}
}

// stepTwosOwnerSteps is the notices among told, an issue's owner-steps, that name a run of step 2
// of its task.
func stepTwosOwnerSteps(t *testing.T, told []record.Notice) []record.Notice {
	t.Helper()
	var of []record.Notice
	for _, notice := range told {
		if notice.OwnerStep != nil && notice.OwnerStep.Kind == record.PlaceStep && notice.OwnerStep.Place == 2 {
			of = append(of, notice)
		}
	}
	return of
}
