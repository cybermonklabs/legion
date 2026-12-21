package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A first-phase row queued before the owner reported design may survive the upgrade.
// An actual start receipt, not a design approval or publication, releases this fence.
func (r *outbox) waitForWorkStart(ctx context.Context, issue record.Issue, start record.SuperviseRequest, token claim.Token) error {
	if issue.WorkStart != nil || start.Phase == "" || start.Entry == 0 || start.ResendEntry || start.News {
		return nil
	}
	var first bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
		if err == nil && found {
			first = run.Entry.Entry == start.Entry && run.Entry.From == phase.Admitted
		}
		return err
	}); err != nil {
		return fmt.Errorf("read the first phase of %s: %w", issue.Key, err)
	}
	if first {
		return routineWaiting{err: wait.Errorf("the first phase of %s waits for its architect's design report", issue.Key)}
	}
	return nil
}
