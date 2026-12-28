package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

const wakeHeldDeliveries = 5

const heldWakeLine = "listener holds a message whose wake is neither stored nor owed"

type wakeHolds struct {
	lifetime context.Context
	mu       sync.Mutex
	passes   map[uint64]int
	late     map[string]map[uint64]heldWakeSource
	running  sync.WaitGroup
	// beatEvery is the progress interval, a third of the consumer's acknowledgement wait outside tests.
	beatEvery time.Duration
}

func newWakeHolds(lifetime context.Context) *wakeHolds {
	return &wakeHolds{
		lifetime: lifetime, passes: make(map[uint64]int),
		late: make(map[string]map[uint64]heldWakeSource), beatEvery: listenerConsumerAckWait() / 3,
	}
}

type heldWakeSource struct {
	storedAt time.Time
	expires  time.Time
}

func (w *wakeHolds) markLate(metadata *nats.MsgMetadata, expires time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pending := w.late[metadata.Consumer]
	if pending == nil {
		pending = make(map[uint64]heldWakeSource)
		w.late[metadata.Consumer] = pending
	}
	pending[metadata.Sequence.Stream] = heldWakeSource{storedAt: metadata.Timestamp, expires: expires}
}

func (w *wakeHolds) settled(metadata *nats.MsgMetadata) {
	if metadata.NumDelivered <= listenerLastAttempt {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.late[metadata.Consumer], metadata.Sequence.Stream)
}

func (w *wakeHolds) registerMetrics(met *metrics.Registry, clk clock.Clock) {
	met.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "envoy_listener_held_wakes_past_last_attempt", Help: "Held wake sources seen by this listener beyond delivery 20, by durable"},
		{Name: "envoy_listener_oldest_held_wake_past_last_attempt_age_seconds", Help: "Age in seconds of the oldest held wake source seen by this listener beyond delivery 20, by durable"},
	}, func() [][]metrics.GaugeSample {
		w.mu.Lock()
		defer w.mu.Unlock()
		samples := make([][]metrics.GaugeSample, 2)
		now := clk.Now()
		for durable, pending := range w.late {
			var oldest time.Duration
			for sequence, source := range pending {
				if !now.Before(source.expires) {
					delete(pending, sequence)
					continue
				}
				oldest = max(oldest, now.Sub(source.storedAt))
			}
			labels := [][2]string{{"durable", durable}}
			samples[0] = append(samples[0], metrics.GaugeSample{Labels: labels, Value: int64(len(pending))})
			samples[1] = append(samples[1], metrics.GaugeSample{Labels: labels, Value: int64(oldest / time.Second)})
		}
		return samples
	})
}

func retryUnstoredWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, delay time.Duration) {
	if !message.canRetryWake() {
		message.finalize(false)
		return
	}
	deadline := cfg.wakeSourceDeadline(message)
	remaining := max(time.Nanosecond, deadline.Sub(cfg.clk().Now()))
	delivered := message.metadata.NumDelivered
	switch {
	case delivered+wakeHeldDeliveries <= listenerLastAttempt:
		cfg.messagesNAKed.Inc()
		message.finalizeAfter(min(delay, remaining))
	case delivered < listenerLastAttempt:
		cfg.wakeHolds.hold(cfg, message, item, sessionID)
	default:
		if delivered > listenerLastAttempt {
			cfg.wakeHolds.markLate(message.metadata, deadline)
		}
		wait := min(heldWakeWait(delivered-listenerLastAttempt), remaining)
		cfg.logger.DeliveryLog(slog.LevelWarn, heldWakeLine, sessionID, item.Topic, item.EventID, "wake_held",
			slog.Uint64("delivered", delivered), slog.Duration("retry_in", wait))
		cfg.messagesNAKed.Inc()
		message.finalizeAfter(wait)
	}
}

func heldWakeWait(step uint64) time.Duration {
	return listenerConsumerAckWait() * (1 << min(step, 5))
}

func (cfg listenerDeliveryHandlerConfig) sourceMaxAge() time.Duration {
	if cfg.handoff != nil {
		if bound := cfg.handoff.bound(); bound > 0 {
			return bound
		}
	}
	return contracts.DeliveryDuplicateWindow
}

func (cfg listenerDeliveryHandlerConfig) wakeSourceDeadline(message deliveryMessage) time.Time {
	return message.metadata.Timestamp.Add(cfg.sourceMaxAge() - listenerConsumerAckWait())
}

func (w *wakeHolds) hold(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	seq := message.metadata.Sequence.Stream
	w.mu.Lock()
	pass := w.passes[seq] + 1
	w.passes[seq] = pass
	w.mu.Unlock()
	clk := cfg.clk()
	wait := min(heldWakeWait(uint64(pass-1)), max(cfg.wakeSourceDeadline(message).Sub(clk.Now()), 0))
	cfg.logger.DeliveryLog(slog.LevelWarn, heldWakeLine, sessionID, item.Topic, item.EventID, "wake_held",
		slog.Uint64("delivered", message.metadata.NumDelivered), slog.Duration("retry_in", wait))
	w.running.Add(1)
	go func() {
		defer w.running.Done()
		defer w.forget(seq, pass)
		stopBeat := w.beat(func() error { return message.msg.InProgress() })
		defer stopBeat()
		if w.await(clk, wait) {
			return
		}
		cfg.redeliver(message)
	}()
}

// beat keeps the held delivery in progress through the wait and the attempt that follows it, so the
// broker spends no delivery while this listener is still reading followed sessions or retrying.
func (w *wakeHolds) beat(progress func() error) (stop func()) {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		beat := time.NewTicker(w.beatEvery)
		defer beat.Stop()
		for {
			select {
			case <-done:
				return
			case <-beat.C:
				_ = progress()
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

func (w *wakeHolds) await(clk clock.Clock, wait time.Duration) (stopping bool) {
	retry := clk.NewTimer(wait)
	defer retry.Stop()
	select {
	case <-w.lifetime.Done():
		return true
	case <-retry.C():
		return false
	}
}

// wait returns once the local holds and any attempts in progress have stopped.
func (w *wakeHolds) wait(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		w.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

func (w *wakeHolds) forget(seq uint64, pass int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.passes[seq] == pass {
		delete(w.passes, seq)
	}
}
