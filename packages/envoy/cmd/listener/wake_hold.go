package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A source keeps its last deliveries while its wake is neither stored nor owed, so a lasting fault
// spends one of them each time the listener stops, not one each time the wake is tried again.
const wakeHeldDeliveries = 5

const heldWakeLine = "listener holds a message whose wake is neither stored nor owed"

type wakeHolds struct {
	lifetime context.Context
	mu       sync.Mutex
	passes   map[uint64]int
	running  sync.WaitGroup
	// beatEvery is the progress interval, a third of the consumer's acknowledgement wait outside tests.
	beatEvery time.Duration
}

func newWakeHolds(lifetime context.Context) *wakeHolds {
	return &wakeHolds{lifetime: lifetime, passes: make(map[uint64]int), beatEvery: listenerConsumerAckWait() / 3}
}

func retryUnstoredWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, delay time.Duration) {
	switch {
	case !message.canRetryWake():
	case message.metadata.NumDelivered+wakeHeldDeliveries <= consumerMaxDeliver:
		cfg.messagesNAKed.Inc()
		message.finalizeAfter(delay)
	default:
		cfg.wakeHolds.hold(cfg, message, item, sessionID)
	}
}

func heldWakeWait(pass int) time.Duration {
	wait := listenerConsumerAckWait()
	for range pass {
		wait = min(2*wait, owedRetryMax)
	}
	return wait
}

func (cfg listenerDeliveryHandlerConfig) sourceMaxAge() time.Duration {
	if cfg.handoff != nil {
		if bound := cfg.handoff.bound(); bound > 0 {
			return bound
		}
	}
	return contracts.DeliveryDuplicateWindow
}

func (w *wakeHolds) hold(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	seq := message.metadata.Sequence.Stream
	w.mu.Lock()
	pass := w.passes[seq] + 1
	w.passes[seq] = pass
	w.mu.Unlock()
	clk := cfg.clk()
	expiry := message.metadata.Timestamp.Add(cfg.sourceMaxAge())
	wait := min(heldWakeWait(pass-1), max(expiry.Sub(clk.Now()), 0))
	cfg.logger.DeliveryLog(slog.LevelWarn, heldWakeLine, sessionID, item.Topic, item.EventID, "wake_held",
		slog.Uint64("delivered", message.metadata.NumDelivered), slog.Duration("retry_in", wait))
	w.running.Add(1)
	go func() {
		defer w.running.Done()
		defer w.forget(seq, pass)
		stopBeat := w.beat(func() error { return message.msg.InProgress() })
		defer stopBeat()
		stopping := w.await(clk, wait)
		if stopping && message.metadata.NumDelivered < consumerMaxDeliver {
			return
		}
		message.final = stopping || !clk.Now().Before(expiry)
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

// wait returns once every hold has made its last attempt, so a stop at the last delivery attempts
// it while the client, caches and owed store still answer; false when ctx ends first.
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
