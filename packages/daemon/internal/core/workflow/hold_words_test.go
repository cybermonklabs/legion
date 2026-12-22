package workflow

import "testing"

// The merger told to hold while the approval reads no hears why it last reset, in brackets, and no
// brackets where it never reset (INFRA-3570 spec v117, R13 and A8; the copy's hold_words_never_reset
// and hold_words_reset, Witnesses/ApprovalBool.lean at infra-6532/approval-bool 7ae3028a). The task
// stands at its merge after a review step: the merger of a line with no review step holds for no
// approval (tellMerger), so its hold words never name one.
func TestTheMergersHoldWordsNameWhyTheApprovalReset(t *testing.T) {
	t.Parallel()
	pr := PullRequest{State: PullRequestOpen, Head: "h2", Base: "main", Repo: "acme/app", Number: 7}
	merging := Task{ID: "a", At: 2, State: TaskRunning,
		Line: []LineStep{{Phase: Reviewing, Role: Reviewer}, {Phase: Merging, Role: Merger}}}
	for _, tc := range []struct {
		name     string
		resetWhy string
		want     string
		catches  string
	}{
		{name: "hold_words_never_reset", want: "Do not merge pull request acme/app#7 now: its approval reads no; a review that approves the head sets it to yes.",
			catches: "empty brackets told to the merger before a first approval"},
		{name: "hold_words_reset", resetWhy: "the head changed without a forward merge of main",
			want:    "Do not merge pull request acme/app#7 now: its approval reads no (the head changed without a forward merge of main); a review that approves the head sets it to yes.",
			catches: "the reset's reason dropped from the merger's hold words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := pr
			held.ResetWhy = tc.resetWhy
			if got := mergeHoldWords(held, holdWhy(held, merging)); got != tc.want {
				t.Fatalf("the merger's hold words = %q, want %q\nthis case catches: %s", got, tc.want, tc.catches)
			}
		})
	}
}
