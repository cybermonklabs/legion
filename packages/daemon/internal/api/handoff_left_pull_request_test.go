package api

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestHandoffCompleteJudgesNoPullRequestOfTheRepositoryItsIssueLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  record.PullRequestState
		unread bool
		linked bool
	}{
		{name: "merged there", state: record.PullRequestMerged},
		{name: "closed there", state: record.PullRequestClosed},
		{name: "merged there, GitHub failing the read", state: record.PullRequestMerged, unread: true},
		{name: "closed there, GitHub failing the read", state: record.PullRequestClosed, unread: true},
		{name: "merged there and linked, GitHub failing the read", state: record.PullRequestMerged, unread: true, linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			github.set(func(g *handoffGitHub) {
				g.repo, g.pullState = "acme/gadgets", "closed"
				if tc.unread {
					g.fail["pulls"] = http.StatusBadGateway
				}
			})
			h := newWorkflowHandoffHarness(t, github, io.Discard)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			recordPullRequest(t, h, tc.state)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.NewStore().CorrectIssueRepository(ctx, tx, "LEGION-208", "acme/gadgets", "main", "acme/gadgets", time.Now().UTC())
				return err
			}); err != nil {
				t.Fatalf("move LEGION-208's record to acme/gadgets: %v", err)
			}
			if tc.linked {
				if _, err := h.store.Pool().Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('LEGION-208', 'acme/widgets', 42)`); err != nil {
					t.Fatalf("link acme/widgets#42 from LEGION-208: %v", err)
				}
			}
			written := implementer.report("implement", 1)
			answer := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written})

			if tc.unread {
				completion(t, answer)
				want := phase.Implementing
				if tc.linked {
					want = phase.Testing
				}
				if at, row, _ := handoffRecord(t, h, "LEGION-208"); at != want || row == nil || row.HandoffCommit != headSHA {
					t.Fatalf("after the unread completion LEGION-208 is in %s with implementer row %+v, want %s with the completion at %s", at, row, want, headSHA)
				}
				return
			}
			message := refused(t, answer, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
			want := "no open pull request on acme/gadgets legion/LEGION-208; nothing was recorded. Open the pull request and complete again." +
				noCommitAheadRemedy("LEGION-208", `"$LEGION_WORKSPACE"`)
			if message != want {
				t.Fatalf("refusal = %q, want %q", message, want)
			}
			if at, row, _ := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil {
				t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v, want implementing with no row", at, row)
			}
		})
	}
}
