package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheDaemonTellsTheArchitectWhenAReviewFailsOnMain(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()

	r.github.merged(r.number)
	r.publishMergeOf(r.number, r.key, stepRecordsHead, "main")
	testwait.Eventually(t, "the task's own pull request to be recorded as merged", func() bool {
		pr := linkedRow(t, r.st.Pool(), liveRepo, r.number)
		return pr != nil && pr.State == record.PullRequestMerged && pr.HeadSHA == stepRecordsHead
	})
	if got := r.d.state().Issues[r.key].Phase; got != phase.Reviewing {
		t.Fatalf("the merge moved the issue to %s without a reviewer verdict; want reviewing", got)
	}
	req := api.HandoffCompleteRequest{Summary: "The widget fails.", Verdict: "changes", Commit: stepRecordsHead}
	req.Report = reviewHandoffReport(r.key, reviewer.session, req)
	if status, body := r.complete(reviewer, req); status != http.StatusOK {
		t.Fatalf("review failure on main: got %d %s; want 200", status, body)
	}
	reviewer.endTurn()

	type failureNotice struct {
		Kind          string `json:"kind"`
		ReviewFailure struct {
			Task        string   `json:"task"`
			Repo        string   `json:"repo"`
			Number      int      `json:"number"`
			Head        string   `json:"head"`
			FailedTasks []string `json:"failed_tasks"`
		} `json:"review_failure"`
	}
	var notices []failureNotice
	topic := "notifications.role." + string(r.token(claim.RoleArchitect))
	testwait.Eventually(t, "review-failure-on-main notice on the architect's topic", func() bool {
		notices = nil
		for _, published := range r.notices.acceptedOn(topic) {
			var n failureNotice
			if err := json.Unmarshal([]byte(published.Payload), &n); err != nil {
				t.Fatal(err)
			}
			if n.Kind == "review-failure-on-main" {
				notices = append(notices, n)
			}
		}
		return len(notices) > 0
	})
	if len(notices) != 1 {
		t.Fatalf("architect got %d review failure notices, want one", len(notices))
	}
	d := notices[0].ReviewFailure
	if d.Task != "default" || d.Repo != liveRepo || d.Number != r.number || d.Head != stepRecordsHead || !slices.Equal(d.FailedTasks, []string{"default"}) {
		t.Fatalf("architect's failure notice = %+v, want task default, pull request %s#%d, head %s and failed task default", d, liveRepo, r.number, stepRecordsHead)
	}
}
