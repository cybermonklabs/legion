package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func bindingEndsPullRequest(t *testing.T, pool *pgxpool.Pool, number int) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, "acme/widgets", number); err != nil || pr == nil {
			t.Fatalf("read pull request acme/widgets#%d: %v, %v", number, pr, err)
		}
	})
	return *pr
}
