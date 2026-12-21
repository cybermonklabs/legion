package workflow

import (
	"slices"
	"testing"
)

func TestARecordedReviewFailureOnMainSendsAnInformationalNotice(t *testing.T) {
	t.Parallel()
	start := atReviewing("", "")
	start.Rows[3] = completedReviewRow(VerdictFail, DecisionChangesRequested)
	start.Tasks[0].PullState = PullRequestMerged
	start.PullRequest.State = PullRequestMerged
	fact := NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: "synchronize"})
	next, effects := Step(start, fact)
	if got := effectKinds(effects); !slices.Equal(got, []EffectKind{EffectRoleMessage}) {
		t.Fatalf("recorded review failure on main sent %v, want only an informational role message", got)
	}
	if m := effects[0].Message; m.To != cReviewer || m.Role != Reviewer {
		t.Errorf("notice addressed to claim %q role %q, want %q / %q", m.To, m.Role, cReviewer, Reviewer)
	}
	if want := (Told{Kind: ToldFailureOnMain, Key: "LEG-7:3:a:1:0:task a's pull request:h2"}); !slices.Contains(next.Told, want) {
		t.Errorf("told marks = %+v, want %+v", next.Told, want)
	}
	if next.Tasks[0].At != 4 || next.Tasks[0].Pass != 0 {
		t.Errorf("pull request observation moved the task: %+v", next.Tasks[0])
	}
	if _, again := Step(next, fact); len(again) != 0 {
		t.Errorf("repeated observation sent more effects: %v", effectKinds(again))
	}
}
