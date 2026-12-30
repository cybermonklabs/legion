package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
)

const durableUnmovedLine = "the durable cannot move to a new deliver subject; receiving on the one it has"

var errDurableHeld = errors.New("the durable does not deliver to this pod's subscription under this build's policy")

type durableClaimHeld struct {
	subject string
	unbound bool
}

func (e *durableClaimHeld) Error() string {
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

func (r *durableReceiver) takeSubject(ctx context.Context, take *durableTake, info *nats.ConsumerInfo) (name, subject string, err error) {
	if info.PushBound {
		return info.Name, info.Config.DeliverSubject, nil
	}
	foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", errListenerDurableRefused, err)
	}
	if !foreign {
		return info.Name, info.Config.DeliverSubject, nil
	}
	if !take.refused.IsZero() && time.Since(take.refused) >= r.timing.moveRetry {
		corrected, err := r.prepare(ctx, durableReceivable, nil)
		if err != nil {
			return "", "", err
		}
		if corrected.PushBound {
			take.bound()
			return "", "", nil
		}
		r.logger.Warn(durableUnmovedLine, slog.String("consumer", r.consumer), slog.String("deliver_subject", corrected.Config.DeliverSubject))
		return corrected.Name, corrected.Config.DeliverSubject, nil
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
			return "", "", clock.Real().Sleep(ctx, min(r.timing.durablePoll, left))
		}
	}
	return info.Name, r.client.Connection().NewInbox(), nil
}

func (r *durableReceiver) claimDurable(ctx context.Context, name, subject string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := r.durableNow(ctx)
	if err != nil {
		return err
	}
	if info.Name != name {
		return &durableClaimHeld{subject: info.Config.DeliverSubject, unbound: !info.PushBound}
	}
	if info.Config.DeliverSubject != subject {
		if info, err = r.moveDurable(ctx, info, subject); err != nil {
			return err
		}
	}
	foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
	if err != nil {
		return err
	}
	if foreign || info.Name != name || info.Config.DeliverSubject != subject {
		return &durableClaimHeld{subject: info.Config.DeliverSubject, unbound: !info.PushBound}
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
	moved, err := moveListenerDurable(ctx, r.client, r.consumer, info, subject)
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
		r.logger.Info("durable moved to a new deliver subject: another build wrote its policy last",
			slog.String("consumer", r.consumer), slog.String("from", info.Config.DeliverSubject), slog.String("deliver_subject", subject))
	}
	return moved, nil
}

func moveListenerDurable(ctx context.Context, client *bus.Client, consumer string, info *nats.ConsumerInfo, subject string) (*nats.ConsumerInfo, error) {
	if err := client.MarkerUnread(); err != nil {
		return nil, err
	}
	if client.ConsumerNames() == consumernames.ModeFresh {
		own, _, err := freshDurableUnderPolicy(client, consumer, info)
		if err != nil {
			return nil, err
		}
		own.DeliverSubject = subject
		if err := client.UpdateConsumer(ctx, own); err != nil {
			return nil, err
		}
		moved, err := client.JS().ConsumerInfo(bus.Stream, info.Name, nats.Context(ctx))
		eventline.APIError("moveListenerDurable", "CONSUMER.INFO", err)
		return moved, err
	}
	own := info.Config
	applyListenerConsumerPolicy(&own)
	own.DeliverSubject = subject
	moved, err := client.JS().UpdateConsumer(bus.Stream, &own, nats.Context(ctx))
	eventline.APIError("moveListenerDurable", "CONSUMER.CREATE", err)
	return moved, err
}

func durableRefusalCode(err error) (nats.ErrorCode, bool) {
	var legacy *nats.APIError
	if errors.As(err, &legacy) {
		return legacy.ErrorCode, true
	}
	var current *jetstream.APIError
	if errors.As(err, &current) {
		return nats.ErrorCode(current.ErrorCode), true
	}
	return 0, false
}

func anotherBuildsDurable(client *bus.Client, consumer string, info *nats.ConsumerInfo) (bool, error) {
	if client.ConsumerNames() == consumernames.ModeFresh {
		_, foreign, err := freshDurableUnderPolicy(client, consumer, info)
		return foreign, err
	}
	own := info.Config
	applyListenerConsumerPolicy(&own)
	return !reflect.DeepEqual(own, info.Config), nil
}

func freshDurableUnderPolicy(client *bus.Client, consumer string, info *nats.ConsumerInfo) (jetstream.ConsumerConfig, bool, error) {
	current, err := jetstreamConfig(info.Config)
	if err != nil {
		return jetstream.ConsumerConfig{}, false, err
	}
	create, err := jetstreamConfig(durableCreateConfig(client, info.Config.Durable, consumer))
	if err != nil {
		return jetstream.ConsumerConfig{}, false, err
	}
	own, foreign := bus.CorrectedConfig(current, create)
	return own, foreign, nil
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

func (r *durableReceiver) keepsDurable(t *receiveTerm, conn *nats.Conn, reconnects uint64, info *nats.ConsumerInfo) (bool, error) {
	r.mu.Lock()
	own := info.Config.DeliverSubject == t.subject
	r.mu.Unlock()
	switch {
	case info.PushBound && !own:
		return false, nil
	case info.PushBound && r.judged(t, conn, reconnects):
		return true, nil
	}
	foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
	return !foreign, err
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
	foreign, err := anotherBuildsDurable(r.client, r.consumer, info)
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
	keep := !foreign && info.Config.DeliverSubject == t.subject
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
	corrected, err := correctListenerDurable(ctx, r.client, r.consumer, info)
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
	return answered || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, bus.ErrMarkerUnread)
}

func (r *durableReceiver) leaveDurable(t *receiveTerm) {
	t.leaveOnce.Do(func() {
		r.logger.Info("another build can hold the durable; ending this pod's subscription to wait it out", slog.String("consumer", r.consumer))
		close(t.leave)
	})
}
