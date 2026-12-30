package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An approval of h1 stands at h2 where the pull request's stored forward-merge answer, read from h1 to
// h2 on its base, says that h2 adds only merges of the base. Any other answer, or a push on its way,
// leaves it set aside as an approval of other code.
func TestAnApprovalStandsAtAHeadThatOnlyMergesTheBase(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	carries := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: "h1", To: "h2", BaseMergesOnly: &yes, ConflictMerges: []string{}}
	other := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: "h1", To: "h2", BaseMergesOnly: &no, ConflictMerges: []string{}}
	unread := dispatch.ForwardMergeAnswer{From: "h1", To: "h2", Reason: "the worker failed"}
	read := func(from, head, base string, answer *dispatch.ForwardMergeAnswer) *record.ForwardRead {
		return &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "r", Task: "a", Repo: "o/r", Number: 7,
			BaseBranch: base, From: from, Head: head, Carry: true}, Answer: answer}
	}
	for _, tc := range []struct {
		name   string
		read   *record.ForwardRead
		pushes []record.ClassifiedPush
		stands bool
	}{
		{name: "Dispatch answered that h2 only merges the base into h1", read: read("h1", "h2", "main", &carries), stands: true},
		{name: "control: no read", read: nil},
		{name: "a read not answered yet", read: read("h1", "h2", "main", nil)},
		{name: "Dispatch answered that h2 adds other commits", read: read("h1", "h2", "main", &other)},
		{name: "Dispatch could not read the pair", read: read("h1", "h2", "main", &unread)},
		{name: "an answer from another commit", read: read("h0", "h2", "main", &carries)},
		{name: "an answer for an earlier head", read: read("h1", "h1b", "main", &carries)},
		{name: "an answer on another base", read: read("h1", "h2", "release", &carries)},
		{name: "a push from h2 on its way", read: read("h1", "h2", "main", &carries),
			pushes: []record.ClassifiedPush{{SHA: "h3", Before: "h2", Sender: "author"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "o/r", Number: 7,
				Base: "main", HeadSHA: "h2", ForwardRead: tc.read, Pushes: tc.pushes}
			if got := ApprovalStands(pr, "h1"); got != tc.stands {
				t.Errorf("ApprovalStands of h1 at h2 = %t, want %t", got, tc.stands)
			}
			if got, want := ApprovalSetAside(pr, "h1"), !tc.stands && len(tc.pushes) == 0; got != want {
				t.Errorf("ApprovalSetAside of h1 at h2 = %t, want %t", got, want)
			}
			if !ApprovalStands(pr, "h2") && len(tc.pushes) == 0 {
				t.Error("an approval of the head itself no longer stands")
			}
		})
	}
}
