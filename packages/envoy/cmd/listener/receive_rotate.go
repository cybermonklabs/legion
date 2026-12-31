package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const durableUnmovedLine = "the durable cannot move to a new deliver subject; receiving on the one it has"

const durableUnnamedLine = "the durable's deliver subject does not name the account that holds the stream; this listener hears it only while it shares that account"

const durableHeardByAnother = "NATS refuses to move it while another subscriber hears that subject; this listener receives there and tries the move again"

const durableUnheard = "NATS refuses to move it while another subscriber hears that subject, and this listener cannot hear it; this listener receives nothing and tries the move again"

const heardReads = 6

var errDurableHeld = errors.New("the durable does not deliver to this pod's subscription under this build's policy")

type durableClaimHeld struct {
	subject string
	unbound bool
	unheard bool
}

func (e *durableClaimHeld) Error() string {
	if e.unheard {
		return fmt.Sprintf("%s: it delivers to %s, which this listener cannot hear", errDurableHeld, e.subject)
	}
	return fmt.Sprintf("%s: it delivers to %s", errDurableHeld, e.subject)
}

func (e *durableClaimHeld) Unwrap() error {
	return errDurableHeld
}

type durableTake struct {
	start       time.Time
	alarm       alarmThrottle
	outstanding time.Time
	refused     time.Time
}

func (w *durableTake) bound() {
	w.outstanding, w.refused = time.Time{}, time.Time{}
}

func (r *durableReceiver) overdue(take *durableTake, reason string) {
	waited := time.Since(take.start)
	r.mu.Lock()
	alarm := take.alarm.due(r.timing, time.Now(), waited)
	r.mu.Unlock()
	if alarm {
		r.alarm(reason, waited)
	}
}

func (r *durableReceiver) takeSubject(ctx context.Context, take *durableTake, info *nats.ConsumerInfo) (string, error) {
	if info.PushBound {
		return info.Config.DeliverSubject, nil
	}
	if !r.anothersDurable(info) {
		return info.Config.DeliverSubject, nil
	}
	if !take.refused.IsZero() && time.Since(take.refused) >= r.timing.moveRetry {
		corrected, err := r.prepare(ctx, durableReceivable, nil)
		if err != nil {
			return "", err
		}
		if corrected.PushBound {
			take.bound()
			return "", nil
		}
		if r.client.OwnReply(corrected.Config.DeliverSubject) {
			r.logger.Warn(durableUnmovedLine, slog.String("consumer", r.consumer), slog.String("deliver_subject", corrected.Config.DeliverSubject))
		}
		return corrected.Config.DeliverSubject, nil
	}
	if info.NumAckPending > 0 {
		now := time.Now()
		if take.outstanding.IsZero() {
			take.outstanding = now
			r.logger.Info("another build left messages outstanding on the durable; giving it one ack wait to acknowledge them",
				slog.String("consumer", r.consumer), slog.Int("ack_pending", info.NumAckPending))
		}
		if left := listenerConsumerAckWait() - now.Sub(take.outstanding); left > 0 {
			r.overdue(take, "another build's messages are outstanding on the durable")
			return "", clock.Real().Sleep(ctx, min(r.timing.durablePoll, left))
		}
	}
	return r.client.NewInbox(), nil
}

func (r *durableReceiver) unnamed(subject, reason string) {
	r.mu.Lock()
	due := reason != r.unnamedReason || time.Since(r.unnamedAt) >= r.timing.unnamedEvery
	if due {
		r.unnamedReason, r.unnamedAt = reason, time.Now()
	}
	r.mu.Unlock()
	if due {
		r.logger.Error(durableUnnamedLine, slog.String("consumer", r.consumer), slog.String("deliver_subject", subject), slog.String("reason", reason))
	}
}

// moveAgain tries, once in each timing.moveAgain, to move a durable that a running term receives at
// an address which is not under this listener's reply prefix. NATS refuses a move while anybody hears
// the old address, this pod included, so the try stops hearing it first. The pod then hears wherever
// the durable delivers, the old address again after a refusal. What is sent while nobody of this pod
// hears comes again: after a move at once, after a refusal when its ack wait ends.
func (r *durableReceiver) moveAgain(ctx context.Context, t *receiveTerm) error {
	r.mu.Lock()
	kept, due := t.subject, time.Since(t.moveTried) >= r.timing.moveAgain
	r.mu.Unlock()
	if !due || r.client.OwnReply(kept) {
		return nil
	}
	if err := r.moveUnheard(ctx, t); err != nil && ctx.Err() == nil {
		reason := err.Error()
		if errors.Is(err, errDurableHeld) {
			reason = durableHeardByAnother
		}
		r.unnamed(kept, reason)
	}
	if err := r.resubscribe(ctx); err != nil {
		return fmt.Errorf("hear the durable again after a try to move it: %w", err)
	}
	return nil
}

func (r *durableReceiver) moveUnheard(ctx context.Context, t *receiveTerm) error {
	r.rebindMu.Lock()
	defer r.rebindMu.Unlock()
	r.mu.Lock()
	if r.term != t || t.sub == nil || t.bindCtx.Err() != nil {
		r.mu.Unlock()
		return nil
	}
	old := t.sub
	t.sub, t.judgedOn, t.moveTried = nil, nil, time.Now()
	r.subscribed.Store(&termSubscription{})
	r.mu.Unlock()
	_ = old.Unsubscribe()
	defer t.noteInHand()()
	return r.claimDurable(ctx, r.client.NewInbox())
}

// claimDurable has the durable deliver to subject, which this pod hears. A subject that is not under
// this listener's reply prefix may lie in the account of the store alone: then the server never binds
// the durable to this pod's subscription, and the claim fails.
func (r *durableReceiver) claimDurable(ctx context.Context, subject string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := r.durableNow(ctx)
	if err != nil {
		return err
	}
	if info.Config.DeliverSubject != subject {
		if info, err = r.moveDurable(ctx, info, subject); err != nil {
			return err
		}
	}
	if anotherBuildsDurable(info) || info.Config.DeliverSubject != subject {
		return &durableClaimHeld{subject: info.Config.DeliverSubject, unbound: !info.PushBound}
	}
	if r.client.OwnReply(subject) {
		return nil
	}
	for read := 0; !info.PushBound; read++ {
		if read == heardReads {
			return &durableClaimHeld{subject: subject, unheard: true}
		}
		if err := clock.Real().Sleep(ctx, durableProbeConfirm); err != nil {
			return err
		}
		if info, err = r.durableNow(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (r *durableReceiver) durableNow(ctx context.Context) (*nats.ConsumerInfo, error) {
	info, err := listenerDurable(ctx, r.client, r.consumer)
	if err == nil && info == nil {
		err = nats.ErrConsumerNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the durable consumer: %w", err)
	}
	return info, nil
}

func (r *durableReceiver) moveDurable(ctx context.Context, info *nats.ConsumerInfo, subject string) (*nats.ConsumerInfo, error) {
	moved, err := moveListenerDurable(ctx, r.client, info, subject)
	if err != nil || moved.Config.DeliverSubject != subject {
		read, readErr := r.durableNow(ctx)
		if readErr != nil {
			return nil, errors.Join(err, readErr)
		}
		code, _ := durableRefusalCode(err)
		if err != nil && code != nats.JSErrCodeConsumerNameExists && read.Config.DeliverSubject != subject {
			return nil, fmt.Errorf("move the durable consumer to a new deliver subject: %w", err)
		}
		moved = read
	}
	if moved.Config.DeliverSubject == subject {
		r.logger.Info("durable moved to a deliver subject of this listener's own",
			slog.String("consumer", r.consumer), slog.String("from", info.Config.DeliverSubject), slog.String("deliver_subject", subject))
	}
	return moved, nil
}

func moveListenerDurable(ctx context.Context, client *bus.Client, info *nats.ConsumerInfo, subject string) (*nats.ConsumerInfo, error) {
	own := info.Config
	applyListenerConsumerPolicy(&own)
	own.DeliverSubject = subject
	moved, err := client.JS().UpdateConsumer(bus.Stream, &own, nats.Context(ctx))
	eventline.APIError("moveListenerDurable", "CONSUMER.CREATE", err)
	return moved, err
}

func durableRefusalCode(err error) (nats.ErrorCode, bool) {
	var answered *nats.APIError
	if errors.As(err, &answered) {
		return answered.ErrorCode, true
	}
	return 0, false
}

func anotherBuildsDurable(info *nats.ConsumerInfo) bool {
	own := info.Config
	applyListenerConsumerPolicy(&own)
	return !reflect.DeepEqual(own, info.Config)
}

func (r *durableReceiver) anothersDurable(info *nats.ConsumerInfo) bool {
	return anotherBuildsDurable(info) || !r.client.OwnReply(info.Config.DeliverSubject)
}

func receiveReconnects(ctx context.Context, conn *nats.Conn) (uint64, error) {
	count, _, err := bus.Bounded(ctx, nil, func() (uint64, error) {
		return conn.Stats().Reconnects, nil
	})
	return count, err
}

func (r *durableReceiver) judged(t *receiveTerm, conn *nats.Conn, reconnects uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return t.judgedOn == conn && t.judgedReconnects == reconnects
}

func (r *durableReceiver) keepsDurable(t *receiveTerm, conn *nats.Conn, reconnects uint64, info *nats.ConsumerInfo) bool {
	r.mu.Lock()
	own := info.Config.DeliverSubject == t.subject
	r.mu.Unlock()
	switch {
	case info.PushBound && !own:
		return false
	case info.PushBound && r.judged(t, conn, reconnects):
		return true
	}
	return !anotherBuildsDurable(info)
}

func (r *durableReceiver) judgeReconnect(ctx context.Context, t *receiveTerm, conn *nats.Conn) error {
	reconnects, err := receiveReconnects(ctx, conn)
	if err != nil {
		return err
	}
	if r.judged(t, conn, reconnects) {
		return nil
	}
	info, err := r.durableNow(ctx)
	if err != nil {
		return err
	}
	after, err := receiveReconnects(ctx, conn)
	if err != nil {
		return err
	}
	if after != reconnects {
		return bus.ErrReconnecting
	}
	r.mu.Lock()
	current := r.term == t && t.conn == conn
	keep := !anotherBuildsDurable(info) && info.Config.DeliverSubject == t.subject
	if current && keep {
		t.judgedOn, t.judgedReconnects = conn, reconnects
	}
	r.mu.Unlock()
	if current && !keep {
		r.leaveDurable(t)
	}
	return nil
}

func (r *durableReceiver) repairInPlace(ctx context.Context, t *receiveTerm, conn *nats.Conn) time.Duration {
	r.rebindMu.Lock()
	defer r.rebindMu.Unlock()
	err := r.judgeReconnect(ctx, t, conn)
	if err == nil || ctx.Err() != nil || errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, errListenerDurableRefused) {
		return 0
	}
	r.logger.Warn("durable read after a reconnect failed; retrying", slog.String("consumer", r.consumer), slog.String("error", err.Error()))
	return r.timing.durablePoll
}

func (r *durableReceiver) correctReceived(ctx context.Context, t *receiveTerm, conn *nats.Conn, before uint64, info *nats.ConsumerInfo) error {
	after, err := receiveReconnects(ctx, conn)
	if err != nil {
		return nil
	}
	if after != before || !r.judged(t, conn, before) {
		if err := r.judgeReconnect(ctx, t, conn); err != nil {
			r.logger.Warn("durable read after a reconnect failed; its policy stays as it is", slog.String("consumer", r.consumer), slog.String("error", err.Error()))
		}
		return nil
	}
	_, err = r.correctJudged(ctx, t, conn, before, info)
	if errors.Is(err, errDurableHeld) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("correct the durable consumer's policy: %w", err)
	}
	return nil
}

func (r *durableReceiver) correctJudged(ctx context.Context, t *receiveTerm, conn *nats.Conn, before uint64, info *nats.ConsumerInfo) (*nats.ConsumerInfo, error) {
	corrected, err := correctListenerDurable(ctx, r.client, info)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil && corrected == info {
		return info, nil
	}
	after, countErr := receiveReconnects(ctx, conn)
	if err != nil && !durableUpdateRefused(err) || countErr != nil || after != before {
		r.leaveDurable(t)
		return nil, errDurableHeld
	}
	return corrected, err
}

func durableUpdateRefused(err error) bool {
	_, answered := durableRefusalCode(err)
	return answered || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrPermissionViolation)
}

func (r *durableReceiver) leaveDurable(t *receiveTerm) {
	t.leaveOnce.Do(func() {
		r.logger.Info("another build can hold the durable; ending this pod's subscription to wait it out", slog.String("consumer", r.consumer))
		close(t.leave)
	})
}
