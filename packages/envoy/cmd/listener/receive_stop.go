package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
)

func (r *durableReceiver) end(ctx context.Context) {
	r.mu.Lock()
	t := r.term
	t.rebinding.discard()
	r.term = nil
	r.state = receiveStandby
	r.subscribed.Store(nil)
	r.mu.Unlock()
	r.relays.setOwned(false)
	switch {
	case ctx.Err() == nil:
		r.endLost(ctx, t)
	case r.lease == nil:
		r.endWithoutLease(t)
	case r.lease.Holding() && r.lease.Status().Term == t.leaseTerm:
		r.handBack(t)
	default:
		r.endLost(ctx, t)
	}
	t.cancel(nil)
	close(t.stopped)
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
		dropped := len(t.takeQueued())
		r.logger.Info("listener lease lost; stopped receiving the durable", slog.String("consumer", r.consumer), slog.Int("dropped", dropped))
		select {
		case <-t.handled:
		case <-ctx.Done():
		}
		return
	}
	r.settleInHand(t, nil)
	queued := t.takeQueued()
	for _, m := range queued {
		_ = m.Nak()
	}
	r.logger.Info("stopped receiving the durable", slog.String("consumer", r.consumer), slog.Int("naked", len(queued)))
}

func (r *durableReceiver) endWithoutLease(t *receiveTerm) {
	t.stopHandling()
	r.settleInHand(t, nil)
	conn := r.drain(t)
	t.close()
	queued := t.takeQueued()
	sortByStreamSequence(queued)
	for _, m := range queued {
		_ = m.Nak()
	}
	if conn != nil {
		_ = conn.FlushTimeout(receiveFlushWait)
	}
	r.logger.Info("stopped receiving the durable", slog.String("consumer", r.consumer), slog.Int("naked", len(queued)))
}

func (r *durableReceiver) handBack(t *receiveTerm) {
	t.stopHandling()
	r.settleInHand(t, handBackCancel{delay: r.timing.handBackDelay})
	t.handBack(r.timing.handBackDelay)
	r.lease.Unsettle(t.leaseTerm)
	r.mu.Lock()
	conn := t.conn
	r.mu.Unlock()
	_ = conn.FlushTimeout(receiveFlushWait)
	releaseCtx, cancel := context.WithTimeout(context.Background(), handBackReleaseWait)
	err := r.lease.Release(releaseCtx)
	cancel()
	if err != nil {
		r.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
	}
	r.drain(t)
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
	sub, conn := t.sub, t.conn
	t.sub = nil
	r.mu.Unlock()
	if sub == nil {
		return nil
	}
	closed := sub.StatusChanged(nats.SubscriptionClosed)
	if sub.Drain() != nil {
		_ = sub.Unsubscribe()
		return conn
	}
	wait := time.NewTimer(handBackDrainWait)
	defer wait.Stop()
	select {
	case <-closed:
	case <-wait.C:
		_ = sub.Unsubscribe()
	}
	return conn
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
