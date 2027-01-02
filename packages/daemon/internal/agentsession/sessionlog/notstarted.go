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

// EndNotStarted writes the executor's not_started result for one call, fenced.
//
// A not_started result closes the call, so the log writes it only in one transaction that holds
// the session lock, the same lock a lease change, a start and a result take, and only when every
// rule holds:
//
//   - The reporter's registration is current.
//   - The call is planned on the executor, and dir and the reporter are the session's workspace.
//   - A call that started is ended only for the attempt its tool_started names, whatever the
//     lease. A call that never started is ended only while no attempt of it but the one named
//     may still start.
//   - For a call that never started, epoch must be the live lease, unless the attempt's right was
//     consumed: with no attempt, or a right never consumed, the live holder may still run the
//     call. A consumed right comes with the proof that its gate stayed shut, and no other attempt
//     can start past it, so its not_started is the call's end whoever holds the lease. A follower
//     that finds the ended record after a restart writes it so.
//   - An attempt is this executor's attempt of the call, under the reporter's incarnation or an
//     earlier incarnation of the same executor on the same host. A right never consumed is closed
//     with the result, as no_fork, and that close can discharge the last obligation of a pending
//     stop, so the same transaction settles that incarnation's evidence. A consumed right is left
//     consumed: the gate proof is the executor's reading of toolwrap's record, not the reaper's
//     account of the child the right became. Only the reaper-backed abort or a handoff closes
//     it; until then its incarnation owes evidence, and only a fence ends that.
//   - A call that already has a result answers that result's sequence and false and writes no
//     result, but still closes a reserved attempt named, which repairs a result committed while
//     that right stayed open.
//
// result is the executor's own tool_result for call, with status not_started. Its Epoch goes on
// the row as the unfenced door stores it; epoch, not the row's, is what the write is fenced by.
func (l *PG) EndNotStarted(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, epoch int64, dir string, attempt *NotStartedAttempt, result event.Event) (int64, bool, error) {
	checked, call, ok := stepEvent(notStartedDoor, result)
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
		var closedFor *uuid.UUID
		if err := tx.QueryRow(ctx, pg.Write(`select seq, inserted, closed_for from public.agentsession_end_not_started(
				$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, epoch, call, dir,
			attemptID, launcherID, proof, string(checked.Body), checked.Raw, checked.Epoch)).Scan(&seq, &inserted, &closedFor); err != nil {
			return err
		}
		if closedFor == nil {
			return nil
		}
		return settleEvidence(ctx, tx, sid, reporter.ExecutorID, *closedFor)
	})
	if err != nil {
		return 0, false, fmt.Errorf("sessionlog: end %s of %s as not started at epoch %d: %w", call, sid, epoch, launchError(err))
	}
	return seq, inserted, nil
}
