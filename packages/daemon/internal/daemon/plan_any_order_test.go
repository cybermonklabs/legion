package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *ownerStepsRig) pullRequest() *record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestOnBranch(ctx, tx, r.key, claim.IssueBranch(r.key))
		return err
	}); err != nil {
		r.t.Fatalf("read the pull request of %s: %v", r.key, err)
	}
	return pr
}
