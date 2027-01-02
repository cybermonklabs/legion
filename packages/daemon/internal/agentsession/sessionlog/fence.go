package sessionlog

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// FenceExecutor verifies the fence once, then completes each affected session in a separate
// transaction. Repeating it resumes sessions that were not reached before a crash.
func (l *PG) FenceExecutor(ctx context.Context, f Fence) (int64, []uuid.UUID, error) {
	var fenceID int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, pg.Write(`select public.agentsession_fence($1, $2, $3, $4, $5)`,
			f.ExecutorID, f.Incarnation, f.HostRef, f.Method, bearerParameter{token: f.Proof})).Scan(&fenceID)
	})
	if err != nil {
		return 0, nil, fmt.Errorf("sessionlog: fence executor %s: %w", f.ExecutorID, err)
	}
	var sessions []uuid.UUID
	after := uuid.Nil
	for {
		var sid *uuid.UUID
		err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Write(`select public.agentsession_fence_session($1, $2)`, fenceID, after)).Scan(&sid)
		})
		if err != nil {
			return fenceID, sessions, fmt.Errorf("sessionlog: complete executor fence %d: %w", fenceID, err)
		}
		if sid == nil {
			return fenceID, sessions, nil
		}
		if *sid == uuid.Nil || *sid == after {
			return fenceID, sessions, fmt.Errorf("sessionlog: executor fence %d returned an invalid session cursor", fenceID)
		}
		sessions = append(sessions, *sid)
		after = *sid
	}
}

// RecordFinalState records the observed final Kubernetes pod object under its UID. Only a
// fencer's login can call the database function that stores it.
func (l *PG) RecordFinalState(ctx context.Context, uid string, object json.RawMessage) error {
	if uid == "" || !json.Valid(object) {
		return fmt.Errorf("%w: pod UID and a JSON object are required", ErrWriter)
	}
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`select public.agentsession_record_final_state($1, $2)`, uid, string(object)))
		return err
	})
}
