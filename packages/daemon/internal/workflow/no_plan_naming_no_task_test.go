package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The pull request a read naming no task takes, of a run with no plan rows, is the issue's own, on
// its branch, and no other row: every row of such a run names no task. LEGION-208 has no plan
// rows; its own pull request's row is gone, and an earlier generation's open pull request #43
// stands on legion/LEGION-208.b. The read answers none. The fault it catches is a read that takes
// the first row naming no task (pullRequestNamingNoTaskIn), so a run with no plan rows asks a merge
// forward of, or tells its worker about, a pull request on a branch that is not its own.
func TestAReadNamingNoTaskOfARunWithNoPlanRowsReadsOnlyTheIssuesBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-208.b", Base: "main", HeadSHA: "earlier-head", Failing: []string{}})
	engine := testEngine(config.DesignGateRootIssues, nil)
	var prs []record.PullRequest
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		prs, err = engine.store.TaskPullRequestRows(ctx, tx, "LEGION-208")
		return err
	})
	if len(prs) != 1 || prs[0].Number != 43 || prs[0].Task != "" {
		t.Fatalf("the record holds %+v, want #43 alone, naming no task: this test proves nothing without it", prs)
	}
	if got := pullRequestNamingNoTaskIn(prs); got != nil {
		t.Fatalf("the read naming no task of a run with no plan rows takes #%d on %s, want none: its own branch legion/LEGION-208 holds no row", got.Number, got.Branch)
	}
}
