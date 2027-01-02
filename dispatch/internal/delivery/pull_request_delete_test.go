package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// DeletePullRequest deletes the delivery row of repo's pull request number, which a read of GitHub
// begun at readFrom, by the database's clock, judged outside the population of settings. It leaves
// a row that was written since readFrom, and any row once newer settings are saved: it can hold
// newer facts than that judgment. It reports whether it left one, for the caller to judge again.
func DeletePullRequest(ctx context.Context, pool *store.Pool, settings DeliverySettings, repo string, number int, readFrom time.Time) (bool, error) {
	var left bool
	err := duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		left, err = deletePullRequest(ctx, tx, settings, repo, number, readFrom)
		return err
	})
	return err == nil && left, err
}
