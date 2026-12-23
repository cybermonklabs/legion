package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) signalEngineWait() {
	select {
	case w.engineWaitChanged <- struct{}{}:
	default:
	}
}

func (w *workflowRuntime) runEngineWaits(ctx context.Context) {
	for ctx.Err() == nil {
		deadline, err := w.engineWaitPass(ctx)
		if err != nil {
			w.log.Error("could not settle a Dispatch engine wait", "error", err)
			retry := w.clockNow().Add(time.Second)
			deadline = &retry
		}
		var timer *time.Timer
		var due <-chan time.Time
		if deadline != nil {
			timer = time.NewTimer(deadline.Sub(w.clockNow()))
			due = timer.C
		}
		select {
		case <-ctx.Done():
		case <-w.engineWaitChanged:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (w *workflowRuntime) engineWaitPass(ctx context.Context) (*time.Time, error) {
	if err := w.recordEngineWaitFacts(ctx); err != nil {
		return nil, err
	}
	now := w.clockNow()
	var ready []record.EngineWaitKey
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ready, err = record.ReadyEngineWaits(ctx, tx, now)
		return err
	}); err != nil {
		return nil, err
	}
	for _, key := range ready {
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.ResolveEngineWait(ctx, tx, key.AttemptID, key.WaitID, now)
			return err
		}); err != nil {
			return nil, err
		}
	}
	for {
		var pending record.EngineWait
		var found bool
		var deadline *time.Time
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pending, found, err = record.PendingEngineWake(ctx, tx)
			if err != nil || found {
				return err
			}
			deadline, err = record.NextEngineWaitDeadline(ctx, tx)
			return err
		}); err != nil {
			return nil, err
		}
		if !found {
			return deadline, nil
		}
		if err := w.deliverEngineWake(ctx, pending); err != nil {
			return nil, err
		}
	}
}

func (w *workflowRuntime) deliverEngineWake(ctx context.Context, wait record.EngineWait) error {
	var attempt record.SessionAttempt
	var found bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempt, found, err = record.ReadSessionAttempt(ctx, tx, wait.AttemptID)
		return err
	}); err != nil {
		return err
	}
	if !found || attempt.State != record.SessionWanted {
		return nil
	}
	token := claim.Token(attempt.Claim)
	machine, release, ok, err := w.outbox.supervisor.MachineOf(ctx, token)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the waiting session's claim %s is not available", token)
	}
	defer release()
	if machine.View().Session != wait.SessionID {
		return fmt.Errorf("the waiting session no longer holds claim %s", token)
	}
	id := "engine-wait:" + wait.AttemptID + ":" + wait.ID
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: id, NewsOnly: true,
		Task: "Your wait ended. Read your work record in Dispatch."}); err != nil {
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.DeliverEngineWake(ctx, tx, wait, w.clockNow())
	})
}

func (w *workflowRuntime) recordEngineWaitFacts(ctx context.Context) error {
	for {
		var key record.EngineWaitKey
		var attempt record.SessionAttempt
		var found bool
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			key, found, err = record.PendingEngineWaitFact(ctx, tx)
			if err != nil || !found {
				return err
			}
			attempt, found, err = record.ReadSessionAttempt(ctx, tx, key.AttemptID)
			return err
		}); err != nil || !found {
			return err
		}
		if attempt.State != record.SessionWaiting {
			continue
		}
		if err := w.postEngineSessionFact(ctx, attempt, record.SessionWaiting, "waiting", key.WaitID); err != nil {
			return err
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.MarkEngineWaitFact(ctx, tx, key, w.clockNow())
		}); err != nil {
			return err
		}
	}
}
