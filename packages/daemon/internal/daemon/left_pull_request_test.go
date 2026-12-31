package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func row86(t *testing.T, pool *store.Pool) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = ghrepo.Under(ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gizmos")), "acme/widgets", func(name string) (*record.PullRequest, error) {
			return record.NewStore().PullRequestRowByNumber(ctx, tx, name, 86)
		})
		return err
	}); err != nil {
		t.Fatalf("read #86's row: %v", err)
	}
	return pr
}
