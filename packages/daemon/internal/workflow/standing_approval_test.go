package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAMergersTaskStatesWhetherItsOwnApprovalIsPending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer *dispatch.ForwardMergeAnswer
		want   string
	}{
		{name: "the comparison is pending", want: "do not merge"},
		{name: "the comparison carried the approval", answer: &dispatch.ForwardMergeAnswer{Read: true, BaseMergesOnly: true}, want: "merge only head moved"},
		{name: "the comparison rejected the approval", answer: &dispatch.ForwardMergeAnswer{Read: true}, want: "do not merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			approval := &record.ReviewDecision{State: "approved", Head: "reviewed", Base: "main"}
			pr := record.PullRequest{Repo: "acme/widgets", Number: 42, HeadSHA: "moved", Base: "main",
				ForwardRead: &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{From: "reviewed", Head: "moved", BaseBranch: "main"}, Answer: tc.answer}}
			text := pullRequestPart(phase.Merging, &pr, approval, scopedPulls{})
			if !strings.Contains(text, tc.want) || !strings.Contains(text, "moved") || !strings.Contains(text, "main") {
				t.Fatalf("merger task's own pull request says %q, want %q at moved on main", text, tc.want)
			}
			if tc.answer == nil && !strings.Contains(text, "pending") {
				t.Fatalf("merger task says %q, want the approval pending until the comparison answers", text)
			}
		})
	}
}
