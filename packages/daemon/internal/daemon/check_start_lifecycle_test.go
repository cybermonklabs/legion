package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The review's lifecycle control, extended to merge and a close predating a reopen.
func TestDeadlineReadAppliesObservedLifecycle(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"lifecycle control", "deadline reader"} {
		for _, lifecycle := range []string{"closed", "merged", "older close after reopen"} {
			t.Run(route+"/"+lifecycle, func(t *testing.T) {
				due := time.Now().UTC().Truncate(time.Millisecond)
				g := &checkStartGitHub{rulesets: `[]`, runs: []string{`{"total_count":0,"check_runs":[]}`}, statuses: `[]`}
				runner, pool := checkStartRunner(t, g, due)
				observed := time.Now().UTC().Add(time.Millisecond)
				pull := githubPullRequest{State: "closed", UpdatedAt: observed, Merged: lifecycle == "merged", MergeCommitSHA: "merge-86"}
				pull.Head.SHA = "sha-1"
				want, notices := record.PullRequestClosed, 1
				if lifecycle == "merged" {
					want, notices = record.PullRequestMerged, 0
				}
				if lifecycle == "older close after reopen" {
					applyFact(t, pool, "github", "close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: "sha-1", UpdatedAt: observed}, runner.handlers...)
					applyFact(t, pool, "github", "reopen", intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "sha-1", UpdatedAt: observed.Add(2 * time.Minute), Reopened: true}, runner.handlers...)
					pull.UpdatedAt = observed.Add(time.Minute)
					want = record.PullRequestOpen
				}
				runner.readPullRequest = func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error) {
					return githubrest.Client{}, pull, nil
				}
				_, pr, err := issueRecord(t.Context(), pool, runner.records, "LEGION-208")
				if err != nil {
					t.Fatal(err)
				}
				if route == "lifecycle control" {
					w := &workflowRuntime{pool: pool, records: runner.records, handlers: runner.handlers}
					if err := w.applyLifecycleRead(t.Context(), *pr, pull); err != nil {
						t.Fatal(err)
					}
				} else {
					row := record.OutboxRow{ID: 999, Issue: "LEGION-208"}
					payload := record.StallRead{What: record.StallReadCheckStart, Number: pr.Number, Head: pr.HeadSHA, Since: pr.CheckStart.Since}
					if err := runner.checkStartRead(t.Context(), row, payload); err != nil {
						t.Fatal(err)
					}
				}
				_, pr, err = issueRecord(t.Context(), pool, runner.records, "LEGION-208")
				if err != nil {
					t.Fatal(err)
				}
				if pr == nil || pr.State != want || (lifecycle == "merged" && pr.MergeSHA != "merge-86") {
					t.Fatalf("lifecycle read left %+v, want %s", pr, want)
				}
				var got int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind='notice' and payload->>'kind'='pr-closed-unmerged'`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != notices {
					t.Fatalf("%d close notices, want %d", got, notices)
				}
			})
		}
	}
}
