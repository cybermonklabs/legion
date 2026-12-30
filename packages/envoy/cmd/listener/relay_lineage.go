package main

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

const relayCaptureKeep = 2 * time.Second

// keepCapture has the capture subscribe to the consumer of each session the registry places on
// this machine and end every other subscription, at once for a change it is told of
// (captureChanged) and every relayCaptureKeep, and drop the copies older than the ack wait.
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

// captureChanged ends the capture's subscription to sessionID's consumer at once where the session
// left this machine, so a pull request that its relay left takes nothing more, and has keepCapture
// subscribe where it came.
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

// followLease has the capture follow the relay inbox that status names.
func (m *sessionRelays) followLease(status leaseStatus) {
	if m == nil || m.capture == nil {
		return
	}
	m.capture.follow(status.RelayInbox, status.RelayInboxSince)
}

// followLeaseOf has the capture follow l's relay inbox at each standby poll while the relays run,
// so a standby holds the copies of what the holder's requests take before it takes the lease.
func (m *sessionRelays) followLeaseOf(l *lease) {
	if m == nil || m.capture == nil || l == nil {
		return
	}
	l.awaitRelaysBeforeRelease(m.termEnded)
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

// relayInbox is the consumer of sessionID and the subject its relay pulls on, "" for a new inbox of
// the connection, and whether the relay's restart adopts every pull request waiting on the consumer
// (relayCapture.inbox): the lineage and the capture's subscription began a pull request's life and
// relayAdoptMargin ago.
func (m *sessionRelays) relayInbox(sessionID string) (consumer, subject string, adopt bool) {
	if m.capture == nil {
		return "", "", false
	}
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return "", "", false
	}
	before := m.clk().Now().Add(-(m.delivery.consumers.PullExpires() + relayAdoptMargin))
	subject, adopt = m.capture.inbox(consumer, before)
	return consumer, subject, adopt
}

func relayPullOptions(inbox string) []bus.PullOption {
	if inbox == "" {
		return nil
	}
	return []bus.PullOption{bus.PullInbox(inbox)}
}

// relayAdoption is the pull a restart that adopts a consumer's waiting pull requests subscribes
// before it reads the consumer (bus.PullDeferred), and the copies of the deliveries those requests
// took before that, as the capture answered the restart (bus.RestartAdopting).
type relayAdoption struct {
	pull   *bus.SessionPull
	copies []*nats.Msg
}

func (m *sessionRelays) adoptPull(ctx context.Context, sessionID, consumer, inbox string) (*relayAdoption, error) {
	pull, err := m.delivery.consumers.Pull(ctx, sessionID, consumer, bus.PullInbox(inbox), bus.PullDeferred())
	if err != nil {
		return nil, err
	}
	return &relayAdoption{pull: pull}, nil
}

func (a *relayAdoption) restartOptions(capture *relayCapture, consumer string) []bus.RestartOption {
	if a == nil {
		return nil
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

// begin begins the adopted pull (bus.SessionPull.Adopt) with the copies the restart kept the
// consumer for. It answers no pull where there is none, or where the restart made the consumer
// again: the caller then pulls the new consumer.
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

// termEnded answers true once the relays follow no receive term and none of their runs is in
// flight, so none pulls on the lineage's relay inbox; false where ctx ends first.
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
