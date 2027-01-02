package recordtest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// SeedKeptGiveUp writes the given-up record of message that a release before this one kept.
// Today's give-up of an event of an issue that no Legion tree records keeps no record, but the
// records an earlier release kept of such events stay, and replay and discard act on them.
func SeedKeptGiveUp(ctx context.Context, tx pgx.Tx, message record.IntakeMessage, deliveries int,
	reason record.IntakeGiveUpReason, lastError string, at time.Time) (record.IntakeFailure, error) {
	records := record.NewStore()
	failure, err := records.NoteFailure(ctx, tx, message, deliveries, lastError, at)
	if err != nil {
		return record.IntakeFailure{}, err
	}
	if _, err := tx.Exec(ctx, `update intake_failures set given_up_at = $2, give_up_reason = $3, ended_delivery = deliveries,
		updated_at = $2 where id = $1`, failure.ID, at, string(reason)); err != nil {
		return record.IntakeFailure{}, err
	}
	kept, err := records.IntakeRecords(ctx, tx)
	if err != nil {
		return record.IntakeFailure{}, err
	}
	for _, given := range kept {
		if given.ID == failure.ID {
			return given, nil
		}
	}
	return record.IntakeFailure{}, fmt.Errorf("the record %d an earlier release kept is gone", failure.ID)
}
