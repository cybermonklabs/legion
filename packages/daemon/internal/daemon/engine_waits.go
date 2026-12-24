package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/backoff"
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

type engineDeliveryKey struct {
	kind, attempt, wait string
}

const engineWaitRetryBase = time.Second

type engineDeliveryRetry struct {
	at       time.Time
	failures int
	seen     bool
}

type engineDeliveryRetries map[engineDeliveryKey]engineDeliveryRetry

func (r engineDeliveryRetries) try(w *workflowRuntime, key engineDeliveryKey, deliver func() error) error {
	retry := r[key]
	retry.seen = true
	if retry.at.After(w.clockNow()) {
		r[key] = retry
		return nil
	}
	if err := deliver(); err != nil {
		retry.failures++
		retry.at = w.clockNow().Add(backoff.Wait(engineWaitRetryBase, retry.failures))
		r[key] = retry
		return fmt.Errorf("%s for attempt %s, wait %q: %w", key.kind, key.attempt, key.wait, err)
	}
	delete(r, key)
	return nil
}

func (r engineDeliveryRetries) finishPass(deadline *time.Time, complete bool) *time.Time {
	var next time.Time
	for key, retry := range r {
		if !retry.seen {
			if complete {
				delete(r, key)
			}
			continue
		}
		retry.seen = false
		r[key] = retry
		if next.IsZero() || retry.at.Before(next) {
			next = retry.at
		}
	}
	if !next.IsZero() && (deadline == nil || next.Before(*deadline)) {
		return &next
	}
	return deadline
}

type engineWaitPassError struct{ error }

func (e engineWaitPassError) Unwrap() error { return e.error }

func engineWaitNeedsRescan(err error) bool {
	var passErr engineWaitPassError
	return errors.As(err, &passErr)
}

func (w *workflowRuntime) runEngineWaits(ctx context.Context) {
	retries := make(engineDeliveryRetries)
	var failures int
	for ctx.Err() == nil {
		deadline, err := w.engineWaitPass(ctx, retries)
		if err != nil {
			w.log.Error("could not settle a Dispatch engine wait", "error", err)
		}
		if engineWaitNeedsRescan(err) {
			failures++
			retry := w.clockNow().Add(backoff.Wait(engineWaitRetryBase, failures))
			if deadline == nil || retry.Before(*deadline) {
				deadline = &retry
			}
		} else {
			failures = 0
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

func (w *workflowRuntime) engineWaitPass(ctx context.Context, retries engineDeliveryRetries) (*time.Time, error) {
	if !w.engineProjectionReady() {
		return nil, nil
	}
	firstTurns := w.deliverEngineFirstTurns(ctx, retries)
	deadline, err := w.settleEngineWaits(ctx, retries)
	err = errors.Join(firstTurns, err)
	return retries.finishPass(deadline, !engineWaitNeedsRescan(err)), err
}

func (w *workflowRuntime) settleEngineWaits(ctx context.Context, retries engineDeliveryRetries) (*time.Time, error) {
	result := w.recordEngineWaitFacts(ctx, retries)
	now := w.clockNow()
	var ready []record.EngineWaitKey
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ready, err = record.ReadyEngineWaits(ctx, tx, now)
		return err
	}); err != nil {
		return nil, errors.Join(result, engineWaitPassError{err})
	}
	for _, key := range ready {
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.ResolveEngineWait(ctx, tx, key.AttemptID, key.WaitID, now)
			return err
		}); err != nil {
			result = errors.Join(result, engineWaitPassError{err})
		}
	}
	var pending []record.EngineWait
	var deadline *time.Time
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = record.PendingEngineWakes(ctx, tx)
		if err != nil {
			return err
		}
		deadline, err = record.NextEngineWaitDeadline(ctx, tx)
		return err
	}); err != nil {
		return nil, errors.Join(result, engineWaitPassError{err})
	}
	for _, wait := range pending {
		err := retries.try(w, engineDeliveryKey{"deliver wake", wait.AttemptID, wait.ID}, func() error {
			return w.deliverEngineWake(ctx, wait)
		})
		result = errors.Join(result, err)
	}
	return deadline, errors.Join(result, w.recordEngineWakeFacts(ctx, retries))
}

func (w *workflowRuntime) deliverEngineWake(ctx context.Context, wait record.EngineWait) error {
	var started, first bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		started, first, err = record.BeginEngineWake(ctx, tx, wait)
		return err
	}); err != nil || !started {
		return err
	}
	if err := w.sendEngineTurn(ctx, wait.SessionID, "engine-wait:"+wait.AttemptID+":"+wait.ID,
		"Your wait ended. Read your work record in Dispatch."); err != nil {
		if first && errors.Is(err, notify.ErrSessionNotConnected) {
			return errors.Join(err, store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.RejectEngineWake(ctx, tx, wait)
			}))
		}
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.DeliverEngineWake(ctx, tx, wait, w.clockNow())
	})
}

func (w *workflowRuntime) recordEngineWakeFacts(ctx context.Context, retries engineDeliveryRetries) error {
	var pending []record.EngineWaitKey
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = record.PendingEngineWakeFacts(ctx, tx)
		return err
	}); err != nil {
		return engineWaitPassError{err}
	}
	var result error
	for _, key := range pending {
		err := retries.try(w, engineDeliveryKey{"record wake", key.AttemptID, key.WaitID}, func() error {
			var factID string
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				attempt, found, err := record.ReadSessionAttempt(ctx, tx, key.AttemptID)
				if err != nil || !found || (attempt.State != record.SessionRunning && attempt.State != record.SessionWaiting) {
					return err
				}
				factID, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, record.SessionRunning, "running", attempt.Revision, w.clockNow(), key.WaitID)
				return err
			}); err != nil || factID == "" {
				return err
			}
			if err := w.requireEngineFact(ctx, factID); err != nil {
				return err
			}
			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.MarkEngineWakeFact(ctx, tx, key, w.clockNow())
			}); err != nil {
				return err
			}
			w.signalEngineWait()
			return nil
		})
		result = errors.Join(result, err)
	}
	return result
}

func (w *workflowRuntime) sendEngineTurn(ctx context.Context, session, key, text string) error {
	return w.outbox.notices.Send(ctx, notify.Message{
		Target: session, SourceSession: dispatch.DaemonSession(w.dispatchProject),
		Text: text, IdempotencyKey: key, ConnectedOnly: true,
	})
}

func (w *workflowRuntime) deliverEngineFirstTurns(ctx context.Context, retries engineDeliveryRetries) error {
	var turns []record.EngineFirstTurn
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		turns, err = record.ReadyEngineFirstTurns(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return engineWaitPassError{err}
	}
	var result error
	for _, turn := range turns {
		err := retries.try(w, engineDeliveryKey{"deliver first turn", turn.AttemptID, ""}, func() error {
			if err := w.sendEngineTurn(ctx, turn.SessionID, "engine-first-turn:"+turn.AttemptID,
				"Begin the work described under Your work in your session instructions."); err != nil {
				return err
			}
			return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.MarkEngineFirstTurn(ctx, tx, turn, w.clockNow())
			})
		})
		result = errors.Join(result, err)
	}
	return result
}

func (w *workflowRuntime) recordEngineWaitFacts(ctx context.Context, retries engineDeliveryRetries) error {
	var pending []record.EngineWaitKey
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = record.PendingEngineWaitFacts(ctx, tx)
		return err
	}); err != nil {
		return engineWaitPassError{err}
	}
	var result error
	for _, key := range pending {
		err := retries.try(w, engineDeliveryKey{"record wait", key.AttemptID, key.WaitID}, func() error {
			return w.recordEngineWaitFact(ctx, key)
		})
		result = errors.Join(result, err)
	}
	return result
}

func (w *workflowRuntime) recordEngineWaitFact(ctx context.Context, key record.EngineWaitKey) error {
	var factID string
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempt, found, err := record.ReadSessionAttempt(ctx, tx, key.AttemptID)
		if err != nil || !found || attempt.State != record.SessionWaiting {
			return err
		}
		factID, err = record.QueueEngineSessionFact(ctx, tx, w.records, attempt, record.SessionWaiting, "waiting", attempt.Revision, w.clockNow(), key.WaitID)
		return err
	}); err != nil || factID == "" {
		return err
	}
	if err := w.requireEngineFact(ctx, factID); err != nil {
		return err
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.MarkEngineWaitFact(ctx, tx, key, w.clockNow())
	})
}
