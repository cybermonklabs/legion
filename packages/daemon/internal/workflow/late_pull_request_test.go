package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

var lateApplied = time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)

type pullRequestView struct {
	head, decision string
	state          record.PullRequestState
}

func afterEvents(t *testing.T, state record.PullRequestState, facts ...intake.Fact) pullRequestView {
	t.Helper()
	return pullRequestAt(t, appliedEvents(t, state, facts...))
}

func appliedEvents(t *testing.T, state record.PullRequestState, facts ...intake.Fact) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: state, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: "head-c", HeadUpdatedAt: lateApplied, CheckedHead: "head-c",
		Failing: []string{}, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer,
		Decision: &record.ReviewDecision{State: "approved", Head: "head-c"}})
	for i, fact := range facts {
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", fmt.Sprintf("step-%d", i), fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	return pool
}

func pullRequestAt(t *testing.T, pool *pgxpool.Pool) pullRequestView {
	t.Helper()
	var got pullRequestView
	if err := pool.QueryRow(context.Background(), `select coalesce(reviewer.decision ->> 'state', '')
		from pull_requests pr left join phases reviewer on reviewer.issue = pr.issue and reviewer.role = $1
		where pr.issue = $2`, string(claim.RoleReviewer), "LEGION-208").Scan(&got.decision); err != nil {
		t.Fatalf("read the reviewer's decision: %v", err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pr, err := record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
		if err != nil || pr == nil {
			return fmt.Errorf("read pull request: %v", err)
		}
		got.head, got.state = pr.HeadSHA, pr.State
		return nil
	})
	return got
}
