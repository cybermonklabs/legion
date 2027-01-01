package main

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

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
