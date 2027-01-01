package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

var errEndedHandlerWait = errors.New("waiting for the ended term's handler to finish")

func (r *durableReceiver) end(ctx context.Context) {
	r.mu.Lock()
	t := r.term
	t.rebinding.discard()
	r.term = nil
	r.state = receiveStandby
	r.subscribed.Store(nil)
	r.mu.Unlock()
	relayWrites := handBackRelayWritesWait
	if ctx.Err() != nil && (r.lease == nil || r.holds(t)) {
		began := time.Now()
		r.relays.settleAnsweredProbes(r.stopTime(), handBackProbesWait)
		relayWrites = max(relayWrites-time.Since(began), 0)
	}
	r.relays.setOwned(false)
	if t.stopObserving != nil {
		t.stopObserving()
	}
	var status leaseStatus
	if r.lease != nil {
		select {
		case <-t.leave:
			r.lease.Unsubscribed(t.leaseTerm)
		default:
		}
		status = r.lease.Status()
	}
	switch {
	case ctx.Err() == nil:
		r.endLost(ctx, t)
	case r.lease == nil:
		r.endWithoutLease(t)
	case status.Holding && status.Term == t.leaseTerm:
		r.handBack(t, relayWrites)
	default:
		r.endLost(ctx, t)
	}
	t.cancel(nil)
	close(t.stopped)
}

func (r *durableReceiver) holds(t *receiveTerm) bool {
	status := r.lease.Status()
	return status.Holding && status.Term == t.leaseTerm
}

func (r *durableReceiver) stopTime() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopBudget == nil {
		return context.Background()
	}
	return r.stopBudget
}

func (r *durableReceiver) endLost(ctx context.Context, t *receiveTerm) {
	r.mu.Lock()
	sub, conn := t.sub, t.conn
	t.sub = nil
	r.mu.Unlock()
	if sub != nil {
		_ = sub.Unsubscribe()
		_ = conn.FlushTimeout(receiveFlushWait)
	}
	t.close()
	if ctx.Err() == nil {
		queued := t.takeQueued()
		naked := 0
		select {
		case <-t.leave:
			sortByStreamSequence(queued)
			for _, msg := range queued {
				if t.publishAnswer(msg, durableNak, 0) == nil {
					naked++
				}
			}
		default:
		}
		r.logger.Info("listener receive term ended; stopped receiving the durable",
			slog.String("consumer", r.consumer), slog.Int("dropped", len(queued)-naked), slog.Int("naked", naked))
		select {
		case <-t.handled:
			return
		case <-ctx.Done():
			return
		default:
		}
		attempt := time.Now()
		r.failed(attempt, errEndedHandlerWait)
		defer r.succeeded()
		wait := time.NewTimer(time.Until(attempt.Add(r.timing.alarmAfter)))
		defer wait.Stop()
		for {
			select {
			case <-t.handled:
				return
			case <-ctx.Done():
				return
			case <-wait.C:
				r.failed(attempt, errEndedHandlerWait)
				wait.Reset(r.timing.alarmEvery)
			}
		}
	}
	r.settleInHand(t, nil)
	queued := t.takeQueued()
	for _, m := range queued {
		_ = t.publishAnswer(m, durableNak, 0)
	}
	r.logger.Info("stopped receiving the durable", slog.String("consumer", r.consumer), slog.Int("naked", len(queued)))
}

func (r *durableReceiver) endWithoutLease(t *receiveTerm) {
	t.stopHandling()
	r.settleInHand(t, nil)
	r.drain(t)
	t.close()
	queued := t.takeQueued()
	sortByStreamSequence(queued)
	for _, m := range queued {
		_ = t.publishAnswer(m, durableNak, 0)
	}
	conn := r.client.Connection()
	if conn != nil {
		_ = conn.FlushTimeout(receiveFlushWait)
	}
	r.logger.Info("stopped receiving the durable", slog.String("consumer", r.consumer), slog.Int("naked", len(queued)))
}

func (r *durableReceiver) handBack(t *receiveTerm, relayWrites time.Duration) {
	t.stopHandling()
	r.settleInHand(t, handBackCancel{delay: r.timing.handBackDelay})
	budget := r.stopTime()
	t.handBack(r.timing.handBackDelay)
	r.lease.Unsettle(t.leaseTerm)
	conn := r.client.Connection()
	_ = conn.FlushTimeout(receiveFlushWait)
	r.relays.waitCleanStopWrites(budget, relayWrites)
	releaseCtx, cancel := context.WithTimeout(budget, handBackReleaseWait)
	err := r.lease.Release(releaseCtx)
	cancel()
	if err != nil {
		r.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
	}
	drained := r.drainComplete(t)
	if drained {
		readCtx, cancel := context.WithTimeout(budget, r.timing.handBackRead)
		unbound := r.readsUnbound(readCtx, r.lease.releasedWithStaleBinding())
		cancel()
		clearCtx, cancel := context.WithTimeout(budget, handBackClearWait)
		if err := r.lease.Drained(clearCtx, unbound); err != nil {
			r.logger.Warn("listener lease subscription evidence not cleared after drain", slog.String("error", err.Error()))
		}
		cancel()
	}
	t.close()
	handedBack, renaked, dropped := t.handBackCounts()
	fields := []slog.Attr{
		slog.String("consumer", r.consumer),
		slog.Int("handed_back", handedBack),
		slog.Int("renaked_repeats", renaked),
		slog.Int("dropped_repeats", dropped),
	}
	r.logger.Info("handed the durable's messages back to the next holder", fields...)
}

func (r *durableReceiver) readsUnbound(ctx context.Context, again bool) bool {
	for {
		info, err := listenerDurable(ctx, r.client, r.consumer)
		if err != nil {
			return false
		}
		if info == nil || !info.PushBound {
			return true
		}
		if !again || clock.Real().Sleep(ctx, handBackReadEvery) != nil {
			return false
		}
	}
}

type handBackCancel struct {
	delay time.Duration
}

func (handBackCancel) Error() string {
	return "the listener handed the message back to the next holder of its lease"
}

func cancelledRetryDelay(ctx context.Context) time.Duration {
	if cancel, ok := context.Cause(ctx).(handBackCancel); ok {
		return cancel.delay
	}
	return 0
}

func (r *durableReceiver) drain(t *receiveTerm) *nats.Conn {
	r.mu.Lock()
	conn := t.conn
	r.mu.Unlock()
	r.drainComplete(t)
	return conn
}

func (r *durableReceiver) drainComplete(t *receiveTerm) bool {
	r.mu.Lock()
	sub := t.sub
	t.sub = nil
	r.mu.Unlock()
	if sub == nil {
		return true
	}
	closed := sub.StatusChanged(nats.SubscriptionClosed)
	if sub.Drain() != nil {
		_ = sub.Unsubscribe()
		return false
	}
	wait := time.NewTimer(handBackDrainWait)
	defer wait.Stop()
	select {
	case <-closed:
		return true
	case <-wait.C:
		_ = sub.Unsubscribe()
		return false
	}
}

func (r *durableReceiver) settleInHand(t *receiveTerm, cause error) {
	grace := time.NewTimer(r.timing.inflightGrace)
	defer grace.Stop()
	select {
	case <-t.handled:
		return
	case <-grace.C:
	}
	r.logger.Info("cancelling the message in hand after the shutdown grace", slog.String("consumer", r.consumer), slog.String("grace", r.timing.inflightGrace.String()))
	t.cancel(cause)
	wait := time.NewTimer(inflightCancelWait)
	defer wait.Stop()
	select {
	case <-t.handled:
	case <-wait.C:
		r.logger.Warn("the message in hand was still being handled after its cancel", slog.String("consumer", r.consumer))
	}
}
