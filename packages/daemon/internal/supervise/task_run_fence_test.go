package supervise

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
)

// The task-run fence: the review-round sentence, the recorded head and the review contract are the
// daemon's own additions to a launch of its own, and every reviewer case of delivery.go's message
// is guarded by `d.TaskLaunch == nil`, so none of them reaches a task run. A task run's launch is
// sent as its text stands.
func TestATaskRunsLaunchCarriesNoReviewRoundRecordedHeadOrReviewContract(t *testing.T) {
	t.Parallel()
	const (
		launched = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
		task     = "Review the change."
	)
	reviewer := Claim{Role: claim.RoleReviewer, Issue: "LEGION-208", Session: "ses-review", ReviewLaunchHead: launched}
	launch := claim.TaskLaunch{Issue: "LEGION-208", Task: "a", Attempt: "attempt-1"}
	own, _ := Delivery{ID: "outbox:1", Task: task}.message(reviewer, false)
	run, _ := Delivery{ID: "outbox:2", Task: task, TaskLaunch: &launch}.message(reviewer, false)
	for _, part := range []struct{ name, text string }{
		{"the round's sentence", reviewround.RoundSentence("")},
		{"the recorded head", reviewround.LaunchHeadLabel},
		{"the review contract", reviewround.Contract(launched, false)},
	} {
		if !strings.Contains(own, part.text) {
			t.Fatalf("the daemon's own launch to the reviewer carries no %s: %q; this case decides nothing", part.name, own)
		}
		if strings.Contains(run, part.text) {
			t.Errorf("the launch of a task run carries %s: %q, want the task as it stands", part.name, run)
		}
	}
	if !strings.HasPrefix(run, task) {
		t.Errorf("the launch of a task run is sent %q, want it to begin with its task %q", run, task)
	}
}
