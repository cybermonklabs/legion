package api

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A run can still name a pull request from a repository the issue has left. Without a link the
// report waits for the new repository's opened event. With a link the run's repository and
// number still decide the completion.
func TestHandoffCompleteJudgesNoPullRequestOfTheRepositoryItsIssueLeft(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  record.PullRequestState
		linked bool
	}{
		{name: "merged there", state: record.PullRequestMerged},
		{name: "closed there", state: record.PullRequestClosed},
		{name: "merged there and linked", state: record.PullRequestMerged, linked: true},
		{name: "open there and linked", state: record.PullRequestOpen, linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			if !tc.linked || tc.state != record.PullRequestOpen {
				github.set(func(g *handoffGitHub) { g.repo = "sjawhar/legion" })
			}
			h := newWorkflowHandoffHarness(t, github, io.Discard)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			recordPullRequest(t, h, tc.state)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.NewStore().CorrectIssueRepository(ctx, tx, "LEGION-208", "sjawhar/legion", "main", "sjawhar/legion", time.Now().UTC())
				return err
			}); err != nil {
				t.Fatalf("move LEGION-208's record to sjawhar/legion: %v", err)
			}
			if tc.linked {
				if _, err := h.store.Pool().Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('LEGION-208', 'acme/widgets', 42)`); err != nil {
					t.Fatalf("link acme/widgets#42 from LEGION-208: %v", err)
				}
			}
			written := implementer.report("implement", 1)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))
			want := phase.Implementing
			if tc.linked {
				want = phase.Testing
			}
			if at, row, _ := handoffRecord(t, h, "LEGION-208"); at != want || row == nil || row.HandoffCommit != headSHA {
				t.Fatalf("after the completion LEGION-208 is in %s with implementer row %+v, want %s with the report at %s", at, row, want, headSHA)
			}
			served := github.serves()
			if tc.linked && tc.state == record.PullRequestOpen {
				if len(served) != 1 || served[0] != "pulls/42" {
					t.Errorf("GitHub served %v, want just acme/widgets#42", served)
				}
			} else if len(served) != 0 {
				t.Errorf("GitHub served %v, want no requests for an unknown number or a recorded merge", served)
			}
			if !tc.linked {
				applyEntryFact(t, h, handoffEngine(), "opened-43", intake.PullRequestOpened{
					Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-208", Base: "main",
					HeadSHA: headSHA, UpdatedAt: github.pullUpdatedAt,
				})
				assertIssuePhase(t, h, phase.Testing)
			}
		})
	}
}
