package recordtest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func WriteIssue(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	stands, err := heldCopy(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	return records.PutStanding(ctx, tx, issue, stands)
}

func heldCopy(ctx context.Context, tx pgx.Tx, key string) (record.PhaseCopy, error) {
	var at string
	var from, reason *string
	err := tx.QueryRow(ctx, `select phase, held_from, hold_reason from issues where key = $1`, key).Scan(&at, &from, &reason)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return record.PhaseCopy{Phase: phase.Admitted}, nil
	case err != nil:
		return record.PhaseCopy{}, fmt.Errorf("read the copy of %s's phase: %w", key, err)
	}
	stands := record.PhaseCopy{Phase: phase.Phase(at)}
	if from != nil || reason != nil {
		stands.Hold = &record.Hold{}
		if from != nil {
			stands.Hold.From = phase.Phase(*from)
		}
		if reason != nil {
			stands.Hold.Reason = record.HoldReason(*reason)
		}
	}
	return stands, nil
}
