package main

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

// settleAnsweredProbes waits, for wait at most, until each message that a relay paused on and that its session has
// answered since is confirmed to the server. The loss of ownership ends the relays, and with them a confirmation that
// still waits for a read of the consumer.
func (m *sessionRelays) settleAnsweredProbes(ctx context.Context, wait time.Duration) {
	if m == nil || m.cancel == nil || !m.holdsProbe(func(*relayFrame) bool { return true }) {
		return
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, wait)
	defer cancel()
	m.readReplies(ctx)
	for m.holdsProbe(func(frame *relayFrame) bool { return frame.probeReply == bus.RelayReplyDone }) {
		select {
		case <-m.probeSettled:
		case <-ctx.Done():
			m.logger.Warn("session relays still confirming an answered message as the receive term ends")
			return
		}
	}
}

func (m *sessionRelays) holdsProbe(counts func(*relayFrame) bool) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if run := record.owner; run != nil && !run.returned && (run.settling || run.probe != nil && counts(run.probe)) {
			return true
		}
	}
	return false
}

func (m *sessionRelays) endSettling(run *relayRun) {
	m.framesMu.Lock()
	run.settling = false
	m.framesMu.Unlock()
	select {
	case m.probeSettled <- struct{}{}:
	default:
	}
}
