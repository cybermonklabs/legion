package record

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func SettleUnstartedEngineRequest(ctx context.Context, tx pgx.Tx, issue, request string, runEpoch, modeEpoch int64, cause string) error {
	_, err := tx.Exec(ctx, `update session_attempts set state = 'ended', cause = $5, ended_at = clock_timestamp()
		where issue_key = $1 and request_id = $2 and run_epoch = $3 and mode_epoch = $4
		  and replaces_attempt_id is null and state = 'wanted' and receipt_at is null`, issue, request, runEpoch, modeEpoch, cause)
	return err
}
