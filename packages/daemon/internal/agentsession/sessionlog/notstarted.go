package sessionlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ErrAttemptOpen is a call with an attempt that may still start: a right reserved or consumed
// and not closed, or a child that neither started nor ended. Until that attempt is settled, no
// other attempt of the call is admitted, and no result may say the call never ran.
var ErrAttemptOpen = errors.New("sessionlog: an attempt of the call may still start")

// NotStartedAttempt is the launch attempt a not_started result answers for. Proof is the
// executor's account of why that attempt's tool never ran: a right the log never granted, a
// refusal made before the fork, or a gate the executor saw stay shut while the child ended.
type NotStartedAttempt struct {
	AttemptID  uuid.UUID
	LauncherID uuid.UUID
	Proof      string
}

// EndNotStarted writes the executor's not_started result for one call, fenced by the live lease.
//
// A not_started result closes a call that the live lease holder could otherwise still run, so
// the log writes it only in one transaction that holds the session lock, the same lock a lease
// change, a start and a result take, and only when every rule holds:
//
//   - The reporter's registration is current, and epoch is the session's live lease.
//   - The call is planned on the executor, and dir and the reporter are the session's workspace.
//   - Nothing of the call has started. A call that already has a result answers that result's
//     sequence and false, and writes nothing.
//   - With attempt nil, no attempt of the call may still start. With an attempt, it is the
//     reporter's own attempt of this call, no other attempt of it may still start, and a right
//     the log never granted is closed with the result, so no fork can follow it.
//
// result is the executor's own tool_result for call, with status not_started.
func (l *PG) EndNotStarted(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, epoch int64, dir string, attempt *NotStartedAttempt, result event.Event) (int64, bool, error) {
	checked, call, ok := stepEvent(executorDoor, result)
	if !ok || checked.Kind != event.KindToolResult {
		return 0, false, fmt.Errorf("sessionlog: a not_started result must be the executor's tool_result: %w", ErrWriter)
	}
	body, err := event.Decode[event.ToolResult](checked.Body)
	if err != nil || body.Status != event.StatusNotStarted {
		return 0, false, fmt.Errorf("sessionlog: the result of %s is not not_started: %w", call, ErrWriter)
	}
	var attemptID, launcherID *uuid.UUID
	proof := ""
	if attempt != nil {
		attemptID, launcherID, proof = &attempt.AttemptID, &attempt.LauncherID, attempt.Proof
	}
	var seq int64
	var inserted bool
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`select seq, inserted from public.agentsession_end_not_started(
				$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, epoch, call, dir,
			attemptID, launcherID, proof, string(checked.Body), checked.Raw)).Scan(&seq, &inserted)
	})
	if err != nil {
		return 0, false, fmt.Errorf("sessionlog: end %s of %s as not started at epoch %d: %w", call, sid, epoch, launchError(err))
	}
	return seq, inserted, nil
}
