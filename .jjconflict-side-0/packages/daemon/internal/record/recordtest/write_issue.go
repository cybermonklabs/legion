package recordtest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// WriteIssue writes issue through records.PutStanding, the one write of an issue, with the copy of
// its phase and hold the record already holds (issues.phase, held_from, hold_reason), and an issue
// the record does not hold yet at admitted with no hold: the write of a test that sets an issue's
// own fields and makes no move of it, which leaves where the issue stands as it was. The daemon
// computes that copy where it writes an issue (workflow's putStanding); a test that seeds where an
// issue stands takes SeedAt.
func WriteIssue(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	stands, err := heldCopy(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	return records.PutStanding(ctx, tx, issue, stands)
}

// heldCopy is the copy of key's phase and hold the issues row holds, and admitted with no hold for
// a key it holds no row of.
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
