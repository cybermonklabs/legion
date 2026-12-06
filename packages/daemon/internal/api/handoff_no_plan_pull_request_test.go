package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A completion of a run with no plan rows reads only the issue's own pull request. LEGION-211 has
// no plan rows and no pull request on its own branch; an earlier generation's open #43 stands on
// legion/LEGION-211.b. Its completion's position has no pull request, then takes #42 once the
// issue's own row is recorded. The fault it catches is handoffPosition matching the zero task's
// string against each pull request's Task: every row names no task, so it takes #43 instead.
func TestANoPlanCompletionTakesNoPullRequestFromAnotherBranch(t *testing.T) {
	h := newHarness(t)
	const key = "LEGION-211"
	seedIssueAt(t, h, key, phase.Implementing)
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
			Number: 43, Branch: "legion/LEGION-211.b", HeadSHA: "earlier-head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the earlier generation's open pull request: %v", err)
	}
	s := &server{pool: h.store.Pool(), records: records}
	worker := supervise.Claim{Role: claim.RoleImplementer}
	position, err := s.handoffPosition(context.Background(), key, worker, nil)
	if err != nil || position.issue == nil || position.noStep {
		t.Fatalf("read the position of a completion with no plan rows: issue %+v, noStep %t, %v", position.issue, position.noStep, err)
	}
	if position.pullRequest != nil {
		t.Fatalf("the no-plan completion takes #%d on %s, want none: its own branch legion/LEGION-211 holds no row", position.pullRequest.Number, position.pullRequest.Branch)
	}
	seedPullRequest(t, h, key, "own-head")
	position, err = s.handoffPosition(context.Background(), key, worker, nil)
	if err != nil || position.pullRequest == nil || position.pullRequest.Number != 42 || position.pullRequest.Branch != "legion/LEGION-211" {
		t.Fatalf("the no-plan completion's pull request = %+v, %v, want #42 on legion/LEGION-211", position.pullRequest, err)
	}
}
