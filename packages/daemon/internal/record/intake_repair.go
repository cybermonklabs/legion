package record

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// IntakeRepairFailure reads the repair record for one Dispatch event, if one exists.
func IntakeRepairFailure(ctx context.Context, tx pg.Tx, project, consumer string, id uint64, at time.Time) (IntakeFailure, bool, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, pg.Read(`select `+intakeGiveUpColumns+` from intake_failures
		where project = $1 and consumer = $2 and origin = 'repair' and stream_seq = $3 and stored_at = $4`,
		project, consumer, int64(id), at.Truncate(time.Microsecond))))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, false, nil
	}
	return failure, err == nil, err
}
