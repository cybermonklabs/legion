package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	cancelAt, cancelErr := w.settleEngineCancellations(ctx)
	completionErr := w.settleEngineCompletions(ctx)
	startErr := w.settleEngineStarts(ctx)
	firstTurns := w.deliverEngineFirstTurns(ctx)
	deadline, err := w.settleEngineWaits(ctx)
	if cancelAt != nil && (deadline == nil || cancelAt.Before(*deadline)) {
		deadline = cancelAt
	}
	return deadline, errors.Join(cancelErr, completionErr, startErr, firstTurns, err)
}

func (w *workflowRuntime) settleEngineWaits(ctx context.Context) (*time.Time, error) {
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
	if !found || attempt.State != record.SessionWanted || attempt.SessionID != wait.SessionID ||
		attempt.CancelDueAt != nil || attempt.CompletedAt != nil {
		return nil
	}
	if err := w.sendEngineTurn(ctx, wait.SessionID, "engine-wait:"+wait.AttemptID+":"+wait.ID,
		"Your wait ended. Read your work record in Dispatch."); err != nil {
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.DeliverEngineWake(ctx, tx, wait, w.clockNow())
	})
}

func (w *workflowRuntime) sendEngineTurn(ctx context.Context, session, key, text string) error {
	sender, ok := w.outbox.notices.(interface {
		Send(context.Context, notify.Message) error
	})
	if !ok {
		return fmt.Errorf("cannot address session %s without the Envoy sender", session)
	}
	return sender.Send(ctx, notify.Message{
		Target: session, SourceSession: dispatch.DaemonSession(w.dispatchProject),
		Text: text, IdempotencyKey: key, LiveOnly: true,
	})
}

func (w *workflowRuntime) deliverEngineFirstTurns(ctx context.Context) error {
	var turns []record.EngineFirstTurn
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		turns, err = record.ReadyEngineFirstTurns(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return err
	}
	var result error
	for _, turn := range turns {
		text := "This is a new request for this agent key.\nRequest ID: " + turn.RequestID +
			"\nDo the work in the \"Your work\" section of your session instructions."
		if err := w.sendEngineTurn(ctx, turn.SessionID, "engine-first-turn:"+turn.AttemptID, text); err != nil {
			result = errors.Join(result, err)
			continue
		}
		err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.MarkEngineFirstTurn(ctx, tx, turn, w.clockNow())
		})
		result = errors.Join(result, err)
	}
	return result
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
