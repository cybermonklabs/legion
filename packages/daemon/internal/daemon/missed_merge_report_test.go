package daemon

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAMergersReportRecoversADroppedMergeDelivery(t *testing.T) {
	t.Parallel()
	natsURL := os.Getenv(liveNATSURLEnv)
	for _, tc := range []struct {
		name    string
		deliver bool
	}{
		{name: "closed-delivered", deliver: true},
		{name: "closed-dropped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := natsURL
			if broker == "" {
				t.Parallel()
			} else if tc.deliver {
				// The delivered control must not leave events on the live proof's broker.
				broker = testnats.InProcessURL(t)
			}
			r := newDoneByChecksRigWith(t, doneByChecksOptions{natsURL: broker, issues: []doneByChecksIssueSpec{
				{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
			}})
			r.walkToMerging(doneByChecksPull, stepRecordsHead)
			merger := r.worker(claim.RoleMerger)
			r.taskOf(merger)
			if got := r.d.state().Issues[r.key]; got.Phase != phase.Merging || got.PullRequest == nil || got.PullRequest.State != "open" {
				t.Fatalf("before GitHub merges: phase %s, pull request %+v; want merging and an open pull request", got.Phase, got.PullRequest)
			}
			r.standIn.merge(doneByChecksPull, doneByChecksMergeCommit)
			if tc.deliver {
				r.mergeFact(doneByChecksPull)
			}
			status, body := postMergeReport(r, merger, doneByChecksPull, doneByChecksMergeCommit)
			got := r.d.state().Issues[r.key]
			if got.Phase == phase.Merging || got.PullRequest == nil || got.PullRequest.State != "merged" {
				t.Fatalf("GitHub merged #%d (closed delivered: %t), but the daemon is in %s with pull request %+v; handoff answered %d %s",
					doneByChecksPull, tc.deliver, got.Phase, got.PullRequest, status, body)
			}
			pull, _ := r.standIn.pullRequest(doneByChecksPull)
			want := record.Merge{Repo: liveRepo, Number: doneByChecksPull, Head: stepRecordsHead,
				SHA: doneByChecksMergeCommit, Base: "main", MergedAt: pull.mergedAt.UTC().Truncate(time.Second)}
			merge := r.issueRow(r.key).Merge
			merge.MergedAt = merge.MergedAt.UTC()
			if merge != want {
				t.Fatalf("merge snapshot = %+v, want GitHub's answer %+v", merge, want)
			}
			if !tc.deliver && status != http.StatusOK {
				t.Fatalf("verified merge report answered %d %s, want 200", status, body)
			}
			t.Logf("GitHub merged #%d (closed delivered: %t); daemon phase %s, merge commit %s, report status %d",
				doneByChecksPull, tc.deliver, got.Phase, want.SHA, status)
		})
	}
}

func TestAMergeReportCannotAdvanceAnUnconfirmedMerge(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merger := r.worker(claim.RoleMerger)
	r.taskOf(merger)
	refused := func(number int, head, commit, wantCode string) {
		t.Helper()
		status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "merged the pull request", Commit: head,
			MergedPullRequest: &api.MergedPullRequestReport{Repo: liveRepo, Number: number, MergeCommit: commit}})
		if status != http.StatusConflict || !strings.Contains(body, wantCode) {
			t.Fatalf("merge report for #%d at %s answered %d %s, want 409 %s", number, commit, status, body, wantCode)
		}
		if got := r.d.state().Issues[r.key]; got.Phase != phase.Merging || got.PullRequest == nil || got.PullRequest.State != "open" {
			t.Fatalf("a refused report moved the issue: %s, pull request %+v", got.Phase, got.PullRequest)
		}
	}
	refused(doneByChecksPull+1, stepRecordsHead, doneByChecksMergeCommit, "MERGE_REPORT_PULL_REQUEST")
	refused(doneByChecksPull, stepRecordsHead, doneByChecksMergeCommit, "MERGE_REPORT_NOT_CONFIRMED")
	mergeCommit := strings.Repeat("a", 64)
	r.standIn.merge(doneByChecksPull, mergeCommit)
	refused(doneByChecksPull, stepRecordsHead, doneByChecksLaterCommit, "MERGE_REPORT_NOT_CONFIRMED")
	refused(doneByChecksPull, doneByChecksSecondHead, mergeCommit, "MERGE_REPORT_NOT_CONFIRMED")
	status, body := postMergeReport(r, merger, doneByChecksPull, mergeCommit)
	if status != http.StatusOK || r.d.state().Issues[r.key].Phase == phase.Merging {
		t.Fatalf("the confirmed report did not advance: %d %s", status, body)
	}
}

func TestAnEarlierOpenReadDoesNotHideTheMergersLaterReport(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merger := r.worker(claim.RoleMerger)
	r.taskOf(merger)
	before := time.Now()
	if status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "ready to merge", Commit: stepRecordsHead}); status != http.StatusOK {
		t.Fatalf("the merger's earlier handoff answered %d %s, want 200", status, body)
	}
	envoytestwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "a GitHub read that still sees the pull request open", func() bool {
		var pr *record.PullRequest
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pr, err = r.records.MergePullRequestRow(ctx, tx, r.key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return pr != nil && pr.State == record.PullRequestOpen && pr.StateReadAt.After(before)
	})
	r.standIn.merge(doneByChecksPull, doneByChecksMergeCommit)
	status, body := postMergeReport(r, merger, doneByChecksPull, doneByChecksMergeCommit)
	if status != http.StatusOK || r.d.state().Issues[r.key].Phase == phase.Merging {
		t.Fatalf("after an earlier handoff and open read, the verified report did not advance: %d %s", status, body)
	}
}

func TestADeliveredMergeDoesNotLeaveTheMergersCompletionOwed(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{false, true} {
		name := "merged by the merger"
		if queued {
			name = "submitted for a later merge"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
				{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
			}})
			r.walkToMerging(doneByChecksPull, stepRecordsHead)
			merger := r.worker(claim.RoleMerger)
			r.taskOf(merger)
			if queued {
				status, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "ready to submit for a merge", Commit: stepRecordsHead})
				if status != http.StatusOK {
					t.Fatalf("the handoff before submission answered %d %s, want 200", status, body)
				}
				merger.endTurn()
			}
			r.standIn.merge(doneByChecksPull, doneByChecksMergeCommit)
			r.mergeFact(doneByChecksPull)
			if got := r.issueRow(r.key); got.Phase != phase.Verifying || got.MergerCompletionOwed != !queued {
				t.Fatalf("after the delivery: phase %s, completion owed %t; want verifying, owed %t", got.Phase, got.MergerCompletionOwed, !queued)
			}
			if !queued {
				status, body := postMergeReport(r, merger, doneByChecksPull, doneByChecksMergeCommit)
				if status != http.StatusOK || r.issueRow(r.key).MergerCompletionOwed {
					t.Fatalf("the verified report after the delivery did not clear the wait: %d %s", status, body)
				}
			}
		})
	}
}

func TestConcurrentMergeReportsAcknowledgeTheSameCompletion(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	r := newDoneByChecksRigWith(t, doneByChecksOptions{issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
	}})
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merger := r.worker(claim.RoleMerger)
	r.taskOf(merger)
	r.standIn.merge(doneByChecksPull, doneByChecksMergeCommit)

	const summary = "two receipts for the same verified merge"
	reached, release := make(chan string, 2), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(ctx context.Context, source, eventID string, fact intake.Fact) error {
		report, ok := fact.(intake.HandoffComplete)
		if !ok || source != "api" || report.Summary != summary {
			return nil
		}
		reached <- eventID
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	defer restore()
	defer letGo()

	type reply struct {
		status int
		body   string
	}
	answered := make(chan reply, 2)
	for range 2 {
		req := api.HandoffCompleteRequest{GrantID: merger.grant(), Summary: summary, Commit: stepRecordsHead,
			MergedPullRequest: &api.MergedPullRequestReport{Repo: liveRepo, Number: doneByChecksPull, MergeCommit: doneByChecksMergeCommit}}
		go func() {
			status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
			answered <- reply{status, string(body)}
		}()
	}
	first := testwait.ReceiveWithin(t, stepRecordsWait, "the first completion after its preflight read", "no first transaction reached the barrier", reached)
	second := testwait.ReceiveWithin(t, stepRecordsWait, "the second completion after its preflight read", "no duplicate transaction reached the barrier", reached)
	if first == "" || second != first {
		t.Fatalf("the requests reached different facts: %q and %q", first, second)
	}
	letGo()
	for range 2 {
		got := testwait.ReceiveWithin(t, stepRecordsWait, "a merge report response", "no answer after the transaction ran", answered)
		if got.status != http.StatusOK {
			t.Errorf("a verified report answered %d %s, want 200 for both", got.status, got.body)
		}
	}
}

func postMergeReport(r *doneByChecksRig, merger *stepClaimant, number int, mergeCommit string) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(), "summary": "merged the pull request", "verdict": "", "commit": stepRecordsHead,
		"mergedPullRequest": map[string]any{"repo": liveRepo, "number": number, "mergeCommit": mergeCommit},
	}, false)
	return status, string(body)
}
