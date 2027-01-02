package workflowcore_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestTellCloseHoldsTellsEachHoldingLinkOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Merging)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "m1"})
	r.seedPullRequest(record.PullRequest{Number: 43, Branch: "legion/LEGION-208-docs", State: record.PullRequestOpen, HeadSHA: "d1"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.SeedPullRequestLinks(ctx, tx, issueKey, record.PullRequestLink{Repo: "sjawhar/legion", Number: 43})
	})
	tell := workflow.Effect{Kind: workflow.EffectTellCloseHolds, Merge: workflow.PullRequestKey{Repo: "sjawhar/legion", Number: 42}}
	r.carry("holds-1", nil, tell)
	r.carry("holds-2", nil, tell)
	var told []record.Notice
	for _, notice := range payloads[record.Notice](r, "notice") {
		if notice.Kind == "pr-holds-close" {
			told = append(told, notice)
		}
	}
	if len(told) != 1 || !strings.Contains(told[0].Reason, "sjawhar/legion#43 holds the close of LEGION-208") {
		t.Fatalf("the pr-holds-close notices = %+v, want one naming sjawhar/legion#43", told)
	}
}
