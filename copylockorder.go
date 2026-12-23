package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func plantedCopiedAskSources(ctx context.Context, tx pgx.Tx, ledger *Ledger, owner artifactOwner) error {
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	return lockProjectCopies(ctx, tx, owner)
}
