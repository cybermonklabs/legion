package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var errStartPredatesRetirement = errors.New("the start was queued before the claim retired")

func (r *outbox) checkStartRetirement(ctx context.Context, rowID int64, token claim.Token) error {
	var stopped bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stopped, err = r.records.StartPredatesRetirement(ctx, tx, rowID, token)
		return err
	})
	if err != nil {
		return fmt.Errorf("check whether start row %d of %s predates retirement: %w", rowID, token, err)
	}
	if stopped {
		return errStartPredatesRetirement
	}
	return nil
}

func (r *outbox) startFenceError(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token,
	machine *supervise.Machine, err error) error {
	if !errors.Is(err, errStartPredatesRetirement) {
		return err
	}
	if payload.WakeKind != "" || payload.ReleaseResume {
		if err := r.finishCheckerWake(ctx, row, row.Issue, token, machine, errStartPredatesRetirement.Error()); err != nil {
			return err
		}
	} else {
		r.log.Info("outbox start was queued before its claim retired; finished without starting it",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "claim", token)
	}
	return r.owedRowDropped(ctx, row.Issue, payload)
}
