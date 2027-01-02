package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func seedLinkedPullRequests(t *testing.T, pool *pgxpool.Pool, own record.PullRequest, numbers ...int) {
	t.Helper()
	links := make([]record.PullRequestLink, 0, len(numbers))
	for _, n := range numbers {
		p := record.PullRequest{Issue: own.Issue, Repo: own.Repo, Number: n, Branch: fmt.Sprintf("linked-%d", n),
			Base: "main", HeadSHA: own.HeadSHA, State: record.PullRequestOpen, Linked: true}
		seedPR(t, pool, p)
		links = append(links, record.PullRequestLink{Repo: p.Repo, Number: n})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return recordtest.SeedPullRequestLinks(t.Context(), tx, own.Issue, links...)
	})
}

func decisionWords(d *record.ReviewDecision) string {
	if d == nil || d.State == "" {
		return "none"
	}
	return fmt.Sprintf("%s/%d@%s", d.State, d.ReviewID, d.Head)
}
