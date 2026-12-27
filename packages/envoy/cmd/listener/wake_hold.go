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
}

func newWakeHolds(lifetime context.Context) *wakeHolds {
	return &wakeHolds{lifetime: lifetime, passes: make(map[uint64]int)}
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
	go func() {
		defer w.forget(seq, pass)
		stopping := w.await(clk, message, wait)
		if stopping && message.metadata.NumDelivered < consumerMaxDeliver {
			return
		}
		message.final = stopping || !clk.Now().Before(expiry)
		cfg.redeliver(message)
	}()
}

func (w *wakeHolds) await(clk clock.Clock, message deliveryMessage, wait time.Duration) (stopping bool) {
	beat := time.NewTicker(listenerConsumerAckWait() / 3)
	defer beat.Stop()
	retry := clk.NewTimer(wait)
	defer retry.Stop()
	for {
		select {
		case <-w.lifetime.Done():
			return true
		case <-retry.C():
			return false
		case <-beat.C:
			_ = message.msg.InProgress()
		}
	}
}

func (w *wakeHolds) forget(seq uint64, pass int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.passes[seq] == pass {
		delete(w.passes, seq)
	}
}
