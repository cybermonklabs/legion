package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func pullRequestOf(t *testing.T, pool *pgxpool.Pool, repo string, number int) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, repo, number); err != nil {
			t.Fatalf("read pull request %s#%d: %v", repo, number, err)
		}
	})
	return pr
}
