package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A dismissal sets the approval to no and changes no work: the task holds at its merge. A later
// commit is still judged (the owner's ruling of 2026-12-18): the move is owed, a judgement that it
// is no forward merge of main is a change of the work, which returns the task to its testing step,
// and a judgement that it merges main changes nothing. The same holds whichever of the dismissal
// and the synchronize GitHub delivers first, as on a base whose rules dismiss an approval on a push.
func TestACommitAfterADismissalIsJudgedAndAChangeOfTheWorkReturnsTheTask(t *testing.T) {
	t.Parallel()
	dismissal := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11,
		State: "dismissed", CommitID: conflictHead, HeadSHA: conflictHead, Author: testReviewApp, Body: reviewBody("ship it", conflictHead)}
	moved := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"}
	for _, tc := range []struct {
		name         string
		dismissFirst bool
		forward      bool
		want         phase.Phase
	}{
		{name: "the dismissal first, then a plain commit", dismissFirst: true, want: phase.Testing},
		{name: "the dismissal first, then a merge of main", dismissFirst: true, forward: true, want: phase.Merging},
		{name: "the synchronize first, then the dismissal, of a plain commit", want: phase.Testing},
		{name: "the synchronize first, then the dismissal, of a merge of main", forward: true, want: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer),
				Entry: 1, Decision: &record.ReviewDecision{State: "approved", Head: conflictHead, ReviewID: 11}})
			facts := []intake.Fact{dismissal, moved}
			if !tc.dismissFirst {
				facts = []intake.Fact{moved, dismissal}
			}
			for i, fact := range facts {
				applyRefusingNothing(t, pool, readsAfter(time.Duration(2+i)*time.Minute), fact)
			}
			if got, want := recordedPR(t, pool, "LEGION-208").MoveReads, []record.MoveRead{{Before: conflictHead, SHA: forwardHead}}; !reflect.DeepEqual(got, want) {
				t.Fatalf("after the dismissal and the move the move reads are %+v, want %+v owed", got, want)
			}
			if got := issuePhase(t, pool); got != phase.Merging {
				t.Fatalf("with the move's judgement owed the task is in %s, want merging", got)
			}
			applyRefusingNothing(t, pool, readsAfter(5*time.Minute), moveJudged(tc.forward, [2]string{conflictHead, forwardHead}))
			if got := issuePhase(t, pool); got != tc.want {
				t.Fatalf("after the judgement the task is in %s, want %s", got, tc.want)
			}
			if decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision; approving(decision) {
				t.Fatalf("after the judgement the approval is %+v, want it still no", decision)
			}
		})
	}
}
