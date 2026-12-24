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
	r.relays.clearOwned(nil)
	l := r.lease.Load()
	switch {
	case ctx.Err() == nil:
		r.endLost(ctx, t)
	case l == nil:
		r.endWithoutLease(t)
	case l.Holding() && l.Status().Term == t.leaseTerm:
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
	conn, _ := r.drain(t)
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
	handled := r.settleInHand(t, handBackCancel{delay: r.timing.handBackDelay})
	deadline := time.Now().Add(r.timing.lingerMax)
	t.handBack(r.timing.handBackDelay)
	r.lease.Load().Unsettle(t.leaseTerm)
	r.mu.Lock()
	conn := t.conn
	r.mu.Unlock()
	_ = conn.FlushTimeout(receiveFlushWait)
	releaseCtx, cancel := context.WithTimeout(context.Background(), handBackReleaseWait)
	err := r.lease.Load().Release(releaseCtx)
	cancel()
	if err != nil {
		r.logger.Warn("listener lease not released; a standby takes it once it expires", slog.String("error", err.Error()))
	}
	lingered, end := r.linger(deadline)
	_, drained := r.drain(t)
	t.close()
	marked, why := r.markHandBack(end, drained, handled)
	handedBack, renaked, dropped := t.handBackCounts()
	fields := []slog.Attr{
		slog.String("consumer", r.consumer),
		slog.Int("handed_back", handedBack),
		slog.Int64("lingered_ms", lingered.Milliseconds()),
		slog.String("linger_end", string(end)),
		slog.Int("renaked_repeats", renaked),
		slog.Int("dropped_repeats", dropped),
		slog.Bool("hand_back_marked", marked),
	}
	if !marked {
		fields = append(fields, slog.String("no_mark", why))
	}
	r.logger.Info("handed the durable's messages back to the next holder", fields...)
}

func (r *durableReceiver) markHandBack(end lingerEnd, drained, handled bool) (bool, string) {
	switch {
	case end != lingerEndReceiving:
		return false, noMarkNoSuccessor
	case !drained:
		return false, noMarkUndrained
	case !handled:
		return false, noMarkHandlerRunning
	}
	ctx, cancel := context.WithTimeout(context.Background(), listenerStateRequestWait)
	defer cancel()
	marked, err := r.lease.Load().MarkHandBack(ctx)
	switch {
	case err != nil:
		r.logger.Warn("clean hand-back not marked; the next holder settles for an ack wait",
			slog.String("consumer", r.consumer), slog.String("error", err.Error()))
		return false, noMarkWriteFailed
	case !marked:
		return false, noMarkRelease
	}
	return true, ""
}

const (
	noMarkNoSuccessor    = "no successor was receiving when the linger ended"
	noMarkUndrained      = "the server did not confirm the drain"
	noMarkHandlerRunning = "the message in hand was still being handled after its cancel"
	noMarkWriteFailed    = "the mark's write failed"
	noMarkRelease        = "this stop's own release wrote no record, or one beside a lost node's binding"
)

type lingerEnd string

const (
	lingerEndReceiving lingerEnd = "receiving holder seen"
	lingerEndTimeout   lingerEnd = "timeout"
	lingerEndUntaken   lingerEnd = "not taken"
)

func (r *durableReceiver) linger(deadline time.Time) (time.Duration, lingerEnd) {
	start := time.Now()
	bridged := start.Add(r.timing.lingerUntaken + r.timing.lingerPoll)
	if deadline.Before(bridged) {
		deadline = bridged
	}
	poll := time.NewTicker(r.timing.lingerPoll)
	defer poll.Stop()
	untaken := true
	for {
		taken, receiving, err := r.lease.Load().Successor()
		switch {
		case err != nil:
			untaken = false
		case receiving:
			return time.Since(start), lingerEndReceiving
		case taken:
			untaken = false
		}
		switch now := time.Now(); {
		case !now.Before(deadline):
			return time.Since(start), lingerEndTimeout
		case untaken && !now.Before(bridged):
			return time.Since(start), lingerEndUntaken
		}
		<-poll.C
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

func (r *durableReceiver) drain(t *receiveTerm) (*nats.Conn, bool) {
	r.mu.Lock()
	sub, conn := t.sub, t.conn
	t.sub = nil
	r.mu.Unlock()
	if sub == nil {
		return nil, false
	}
	closed := sub.StatusChanged(nats.SubscriptionClosed)
	if sub.Drain() != nil {
		_ = sub.Unsubscribe()
		return conn, false
	}
	wait := time.NewTimer(handBackDrainWait)
	defer wait.Stop()
	select {
	case <-closed:
		return conn, true
	case <-wait.C:
		_ = sub.Unsubscribe()
		return conn, false
	}
}

func (r *durableReceiver) settleInHand(t *receiveTerm, cause error) bool {
	grace := time.NewTimer(r.timing.inflightGrace)
	defer grace.Stop()
	select {
	case <-t.handled:
		return true
	case <-grace.C:
	}
	r.logger.Info("cancelling the message in hand after the shutdown grace", slog.String("consumer", r.consumer), slog.String("grace", r.timing.inflightGrace.String()))
	t.cancel(cause)
	wait := time.NewTimer(inflightCancelWait)
	defer wait.Stop()
	select {
	case <-t.handled:
		return true
	case <-wait.C:
		r.logger.Warn("the message in hand was still being handled after its cancel", slog.String("consumer", r.consumer))
		return false
	}
}
