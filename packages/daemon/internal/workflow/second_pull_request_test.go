package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	replayIssue  = "LEGION-1276"
	replayRepo   = "acme/deploy"
	replayBranch = "legion/LEGION-1276"
	replayCIBase = "legion/LEGION-1276-ci-base"
)

func pullRequestSetOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var sets map[string][]record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		sets, err = record.NewStore().PullRequestSetsOf(t.Context(), tx, []string{key})
		return err
	})
	names := []string{}
	for _, pr := range sets[key] {
		names = append(names, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
	}
	return names
}

func storedPullRequest(t *testing.T, pool *pgxpool.Pool, repo string, number int) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, repo, number)
		return err
	})
	return pr
}
