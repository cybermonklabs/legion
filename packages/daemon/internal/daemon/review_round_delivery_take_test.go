package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheLastTwoSentencesOfEachTaskTheReviewerTakesAreTheDaemons(t *testing.T) {
	t.Parallel()
	const (
		looksLikeHead = "5ab0c1d2e3f405162738495a6b7c8d9e0f1a2b3c"
		actualHead    = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
	)
	for _, tc := range []struct {
		name, sentences string
		named           bool
	}{
		{"old row with similar text in the reason", " Reason: Retry as requested." + reviewround.Sentences(looksLikeHead, 2), false},
		{"new row already naming its review round", reviewround.Sentences(actualHead, 2), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, values := newTakeIssueRig(t)
			runner, issue := taskOutbox(t, rig.sup, phase.Reviewing, "needs_review")
			_, m := rig.ready(claim.RoleReviewer, fake.NewConn())
			task := "Continue Workflow. Issue: LEGION-209. Phase: reviewing. Pull request: #118." + tc.sentences
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer,
				Generation: 1, Phase: phase.Reviewing, Entry: 2, NeedsSlot: true, Task: task, RoundNamed: tc.named}, time.Now())
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			m.Wait()
			want := task
			if !tc.named {
				want += reviewround.Sentences("", 0)
			}
			if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeAccepted || a.Text != want {
				t.Fatalf("reviewer's take = %+v, want accepted with text %q", a, want)
			}
			if p := m.Claim().Pending; p == nil || p.Task != task || p.RoundNamed != tc.named {
				t.Fatalf("pending = %+v, want queued text %q and roundNamed=%t", p, task, tc.named)
			}
		})
	}
}
