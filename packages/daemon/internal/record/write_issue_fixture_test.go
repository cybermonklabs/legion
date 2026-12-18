package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// writeIssue writes issue through records.PutStanding with the copy of its phase and hold the record
// already holds, and an issue the record does not hold yet at admitted with no hold: the write of a
// test that sets an issue's own fields and makes no move of it (recordtest.WriteIssue, which this
// package's own tests cannot import).
func writeIssue(ctx context.Context, tx pgx.Tx, records Store, issue Issue) error {
	var at string
	var from, reason *string
	stands := PhaseCopy{Phase: phase.Admitted}
	err := tx.QueryRow(ctx, `select phase, held_from, hold_reason from issues where key = $1`, issue.Key).Scan(&at, &from, &reason)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read the copy of %s's phase: %w", issue.Key, err)
	default:
		stands.Phase = phase.Phase(at)
		if from != nil || reason != nil {
			stands.Hold = &Hold{}
			if from != nil {
				stands.Hold.From = phase.Phase(*from)
			}
			if reason != nil {
				stands.Hold.Reason = HoldReason(*reason)
			}
		}
	}
	return records.PutStanding(ctx, tx, issue, stands)
}
