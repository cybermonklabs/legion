package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An approval is yes or no (spec v117 R13): yes from an approving review until a reset sets it to
// no, whatever head the pull request stands at now, since Legion reads no earlier approval. A move of
// the head is judged by one rule, ForwardMergeAt: a forward merge of the base resets nothing, and
// until the rule decides, the merge waits (ApprovalWaits), as it waits while a push is on its way.
// The approval stands where it is yes and the merge waits on nothing.
func TestTheApprovalIsYesOrNoAndTheMergeWaitsOnTheComparisonOfAMove(t *testing.T) {
	t.Parallel()
	const approved, moved, other = "h1", "h2", "h3"
	approvedBy := func(ended string) *record.ReviewDecision {
		return &record.ReviewDecision{State: "approved", Head: approved, EndedReason: ended}
	}
	read := func(from, head string, answer *dispatch.ForwardMergeAnswer) *record.ForwardRead {
		return &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{From: from, Head: head, BaseBranch: "main"}, Answer: answer}
	}
	answered := func(only bool) *dispatch.ForwardMergeAnswer {
		return &dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: approved, To: moved,
			ForwardMergeOnly: only, BaseMergesOnly: only, ConflictMerges: []string{}}
	}
	for _, tc := range []struct {
		name                     string
		decision                 *record.ReviewDecision
		forward                  *record.ForwardRead
		pushes                   []record.ClassifiedPush
		yes, decided, fwd, waits bool
		stands                   bool
	}{
		{name: "no decision", yes: false, decided: true, fwd: true},
		{name: "an approval and no move to judge, at a head other than the one it named", decision: approvedBy(""),
			yes: true, decided: true, fwd: true, stands: true},
		{name: "an approval whose move's comparison is on its way", decision: approvedBy(""), forward: read(approved, moved, nil),
			yes: true, decided: false, waits: true},
		{name: "an approval whose move's comparison Dispatch could not read", decision: approvedBy(""),
			forward: read(approved, moved, &dispatch.ForwardMergeAnswer{Read: false, Reason: "the worker timed out"}),
			yes:     true, decided: false, waits: true},
		{name: "an approval whose move only merges the base", decision: approvedBy(""), forward: read(approved, moved, answered(true)),
			yes: true, decided: true, fwd: true, stands: true},
		{name: "an approval whose move does more than merge the base", decision: approvedBy(""), forward: read(approved, moved, answered(false)),
			yes: true, decided: true, fwd: false, stands: false},
		{name: "a comparison of another head judges nothing here", decision: approvedBy(""), forward: read(approved, other, nil),
			yes: true, decided: true, fwd: true, stands: true},
		{name: "an approval with a push on its way", decision: approvedBy(""), pushes: []record.ClassifiedPush{{Before: moved, SHA: other}},
			yes: true, decided: true, fwd: true, waits: true},
		{name: "an approval a reset set to no", decision: approvedBy("the approving review was dismissed"), yes: false, decided: true, fwd: true},
		{name: "a request for changes", decision: &record.ReviewDecision{State: "changes_requested", Head: approved}, decided: true, fwd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := record.PullRequest{State: record.PullRequestOpen, Base: "main", HeadSHA: moved, ReviewDecision: tc.decision,
				ForwardRead: tc.forward, Pushes: tc.pushes}
			if got := Approved(tc.decision); got != tc.yes {
				t.Errorf("Approved = %t, want %t", got, tc.yes)
			}
			if decided, fwd := ForwardMergeAt(pr); decided != tc.decided || decided && fwd != tc.fwd {
				t.Errorf("ForwardMergeAt = %t, %t; want %t, %t", decided, fwd, tc.decided, tc.fwd)
			}
			if got := ApprovalWaits(pr); got != tc.waits {
				t.Errorf("ApprovalWaits = %t, want %t", got, tc.waits)
			}
			if got := ApprovalStands(pr); got != tc.stands {
				t.Errorf("ApprovalStands = %t, want %t", got, tc.stands)
			}
		})
	}
}
