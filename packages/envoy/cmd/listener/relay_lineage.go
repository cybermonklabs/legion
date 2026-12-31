package main

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

const relayCaptureKeep = 2 * time.Second

func (m *sessionRelays) keepCapture(ctx context.Context) {
	tick := time.NewTicker(relayCaptureKeep)
	defer tick.Stop()
	for {
		m.reconcileCapture()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-m.captureWake:
		}
	}
}

func (m *sessionRelays) reconcileCapture() {
	entries, err := m.sessions.List(session.IncludeUnresponsive())
	if err != nil {
		return
	}
	wanted := map[string]bool{}
	for _, entry := range entries {
		if entry.Delivery != session.DeliveryConsumer || entry.MachineID != m.machineID {
			continue
		}
		if consumer, ok := bus.SessionConsumerName(entry.SessionID); ok {
			wanted[consumer] = true
		}
	}
	for consumer := range m.capture.wants() {
		if !wanted[consumer] {
			m.capture.want(consumer, false)
		}
	}
	for consumer := range wanted {
		m.capture.want(consumer, true)
	}
	m.capture.trim()
}

func (m *sessionRelays) captureChanged(sessionID string) {
	if m.capture == nil {
		return
	}
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return
	}
	if entry, err := m.sessions.Get(sessionID); err == nil && entry.Delivery == session.DeliveryConsumer && entry.MachineID == m.machineID {
		select {
		case m.captureWake <- struct{}{}:
		default:
		}
		return
	}
	m.capture.want(consumer, false)
}

func (m *sessionRelays) followLease(status leaseStatus) {
	if m == nil || m.capture == nil {
		return
	}
	m.capture.follow(status.RelayInbox)
}

func (m *sessionRelays) followLeaseOf(l *lease) {
	if m == nil || m.capture == nil || l == nil {
		return
	}
	l.awaitRelaysBeforeRelease(m.termEnded, m.fenceRelays)
	go func() {
		tick := time.NewTicker(leaseStandbyPoll)
		defer tick.Stop()
		for {
			m.followLease(l.Status())
			select {
			case <-m.ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func (m *sessionRelays) relayInbox(sessionID string) (consumer, subject string, adopt bool) {
	if m.capture == nil {
		return "", "", false
	}
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return "", "", false
	}
	before := m.clk().Now().Add(-(m.delivery.consumers.PullExpires() + listenerRelayAdoptMargin))
	subject, adopt = m.capture.inbox(consumer, before)
	return consumer, subject, adopt
}

func relayPullOptions(inbox string) []bus.PullOption {
	if inbox == "" {
		return nil
	}
	return []bus.PullOption{bus.PullInbox(inbox)}
}

type relayAdoption struct {
	pull   *bus.SessionPull
	adopt  bool
	copies []*nats.Msg
}

func (m *sessionRelays) adoptPull(ctx context.Context, sessionID, consumer, inbox string, adopt bool) (*relayAdoption, error) {
	pull, err := m.delivery.consumers.Pull(ctx, sessionID, consumer, bus.PullInbox(inbox), bus.PullDeferred())
	if err != nil {
		return nil, err
	}
	return &relayAdoption{pull: pull, adopt: adopt}, nil
}

func (a *relayAdoption) restartOptions(capture *relayCapture, consumer string) []bus.RestartOption {
	switch {
	case a == nil:
		return nil
	case !a.adopt:
		return []bus.RestartOption{bus.RestartDeferred()}
	}
	return []bus.RestartOption{bus.RestartAdopting(func(ctx context.Context, pending bus.PendingDeliveries) bool {
		var held bool
		a.copies, held = capture.copiesOf(ctx, consumer, pending)
		return held
	})}
}

func (a *relayAdoption) stop() {
	if a != nil && a.pull != nil {
		a.pull.Stop()
		a.pull = nil
	}
}

func (a *relayAdoption) begin(ctx context.Context, start bus.SessionConsumerStart) (*bus.SessionPull, error) {
	if a == nil || a.pull == nil {
		return nil, nil
	}
	if start.Created {
		a.stop()
		return nil, nil
	}
	pull := a.pull
	if err := pull.Adopt(ctx, start, a.copies); err != nil {
		a.stop()
		return nil, err
	}
	return pull, nil
}

func (m *sessionRelays) termEnded(ctx context.Context) bool {
	tick := time.NewTicker(relayHeldPoll)
	defer tick.Stop()
	for m.owned.Load() {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return m.runs.wait(ctx)
}

func (m *sessionRelays) fenceRelays() int {
	return m.delivery.consumers.StopPulls()
}
