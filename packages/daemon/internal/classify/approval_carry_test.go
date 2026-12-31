package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An approval stands only at the head it names: a person's approval, a linked pull request's, the
// merger's instructions and a push's take-back all read it so. Apart from that, ForwardCarries reads the
// pull request's stored answer, from h1 to h2 on its base, that h2 adds only merges of the base; the
// review app's approval of the task's own pull request counts at h2 on it. ForwardPending says that the
// approval's own read of that pair waits for an answer, and ForwardDue that no read of the pair stands,
// so the approval asks one. A push on its way decides none of them.
func TestAnApprovalStandsAtAHeadThatOnlyMergesTheBase(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	carries := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: "h1", To: "h2", BaseMergesOnly: &yes, ConflictMerges: []string{}}
	other := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: "h1", To: "h2", BaseMergesOnly: &no, ConflictMerges: []string{}}
	unread := dispatch.ForwardMergeAnswer{From: "h1", To: "h2", Reason: "the worker failed"}
	read := func(id, from, head, base string, carry bool, answer *dispatch.ForwardMergeAnswer) *record.ForwardRead {
		return &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: id, Task: "a", Repo: "o/r", Number: 7,
			BaseBranch: base, From: from, Head: head, Carry: carry}, Answer: answer}
	}
	approval := record.ApprovalReadPrefix + "r"
	for _, tc := range []struct {
		name    string
		read    *record.ForwardRead
		pushes  []record.ClassifiedPush
		carries bool
		pending bool
		due     bool
	}{
		{name: "Dispatch answered that h2 only merges the base into h1", read: read(approval, "h1", "h2", "main", true, &carries), carries: true},
		{name: "control: no read", due: true},
		{name: "the approval's read, not answered yet", read: read(approval, "h1", "h2", "main", true, nil), pending: true},
		{name: "an attestation's read, not answered yet", read: read("r", "h1", "h2", "main", true, nil)},
		{name: "a merging read, not answered yet", read: read(approval, "h1", "h2", "main", false, nil), due: true},
		{name: "Dispatch answered that h2 adds other commits", read: read(approval, "h1", "h2", "main", true, &other)},
		{name: "Dispatch could not read the pair", read: read(approval, "h1", "h2", "main", true, &unread)},
		{name: "an answer from another commit", read: read(approval, "h0", "h2", "main", true, &carries), due: true},
		{name: "an answer for an earlier head", read: read(approval, "h1", "h1b", "main", true, &carries), due: true},
		{name: "an answer on another base", read: read(approval, "h1", "h2", "release", true, &carries), due: true},
		{name: "a push from h2 on its way", read: read(approval, "h1", "h2", "main", true, &carries), carries: true,
			pushes: []record.ClassifiedPush{{SHA: "h3", Before: "h2", Sender: "author"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "o/r", Number: 7,
				Base: "main", HeadSHA: "h2", ForwardRead: tc.read, Pushes: tc.pushes}
			onItsWay := len(tc.pushes) > 0
			if ApprovalStands(pr, "h1") {
				t.Error("ApprovalStands of h1 at h2 = true, want false: an approval stands only at the head it names")
			}
			if got, want := ApprovalSetAside(pr, "h1"), !onItsWay; got != want {
				t.Errorf("ApprovalSetAside of h1 at h2 = %t, want %t", got, want)
			}
			if got := ForwardCarries(pr, "h1"); got != tc.carries {
				t.Errorf("ForwardCarries of h1 at h2 = %t, want %t", got, tc.carries)
			}
			if got, want := ForwardPending(pr, "h1"), tc.pending && !onItsWay; got != want {
				t.Errorf("ForwardPending of h1 at h2 = %t, want %t", got, want)
			}
			if got, want := ForwardDue(pr, "h1"), tc.due && !onItsWay; got != want {
				t.Errorf("ForwardDue of h1 at h2 = %t, want %t", got, want)
			}
			if !ApprovalStands(pr, "h2") && !onItsWay {
				t.Error("an approval of the head itself no longer stands")
			}
		})
	}
}

// Only the review app's approval submitted on the pull request itself is on it: a person's approval,
// changes requested, an approval submitted on another pull request at the same head and copied to this
// one's round, and one that names no pull request it was submitted on are not. GitHub spells a
// repository's name in any case.
func TestAnApprovalIsOnThePullRequestItWasSubmittedOn(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{Repo: "o/r", Number: 7}
	on := func(repo string, number int) *record.StepPullRequest { return &record.StepPullRequest{Repo: repo, Number: number} }
	for _, tc := range []struct {
		name string
		d    *record.ReviewDecision
		want bool
	}{
		{name: "the review app's approval submitted on it", d: &record.ReviewDecision{State: "approved", Head: "h1", SubmittedOn: on("o/r", 7)}, want: true},
		{name: "its repository spelled in another case", d: &record.ReviewDecision{State: "approved", Head: "h1", SubmittedOn: on("O/R", 7)}, want: true},
		{name: "control: no decision"},
		{name: "a person's approval submitted on it", d: &record.ReviewDecision{State: "approved", Head: "h1", Person: true, SubmittedOn: on("o/r", 7)}},
		{name: "changes requested on it", d: &record.ReviewDecision{State: "changes_requested", Head: "h1", SubmittedOn: on("o/r", 7)}},
		{name: "an approval submitted on another pull request of the repository", d: &record.ReviewDecision{State: "approved", Head: "h1", SubmittedOn: on("o/r", 8)}},
		{name: "an approval submitted on a pull request of another repository", d: &record.ReviewDecision{State: "approved", Head: "h1", SubmittedOn: on("o/l", 7)}},
		{name: "an approval that names no pull request it was submitted on", d: &record.ReviewDecision{State: "approved", Head: "h1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ApprovalOn(pr, tc.d); got != tc.want {
				t.Errorf("ApprovalOn(%+v) = %t, want %t", tc.d, got, tc.want)
			}
		})
	}
}
