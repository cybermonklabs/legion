//go:build testhooks

package main

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAMessageAnEndedListenerPulledDuringTheRestartComesAsAFirstDelivery(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_pulled_during_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	held, heldSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	late := listenerTestEnvelope(topic, "relay-test-late")
	lateData := marshalListenerEnvelope(t, late)
	var pulled sync.Once
	rig.deps.consumers.consumers.SetRequeueFault(func() bool {
		pulled.Do(func() {
			ack, err := rig.harness.client.JS().Publish(topic, lateData)
			if err == nil {
				_, err = pulledByAnEndedListener(testwait.Context(t), rig, sessionID, ack.Sequence)
			}
			if err != nil {
				t.Error(err)
			}
		})
		return false
	})
	rig.relays.setOwned(endlessTerm())
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, held, late)
	for _, frame := range frames {
		if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Errorf("the message at %d, which no session was shown, came with %s %q, want 1", frame.seq, bus.RelayHeaderDelivered, delivered)
		}
	}
}

func TestARelayRestartsAgainWhenTheServerPutNoUnconfirmedMessageBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_put_back_late_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { return asked.Add(1) == 1 })
	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 1), held)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the message back, want 2: the first put nothing back, so only a second brings the message before the ack wait of %s has passed", times, bus.SessionConsumerAckWait)
	}
}

func TestARelayRestartsAgainWhenTheServerPutOnlySomeUnconfirmedMessagesBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_put_back_some_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	missing, missingSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, missingSeq)
	returned, returnedSeq := rig.storeEvent(t, topic)
	if err := pullAsAnEndedListener(t, rig, sessionID, returnedSeq).NakWithDelay(0); err != nil {
		t.Fatalf("return the message at %d: %v", returnedSeq, err)
	}
	newer, _ := rig.storeEvent(t, topic)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { return asked.Add(1) == 1 })
	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 3), missing, returned, newer)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the messages back, want 2: the first left one of them out", times)
	}
}

type heldFirstRequest struct {
	once            sync.Once
	asking, resumed chan struct{}
}

func (h *heldFirstRequest) BeforeRequest(context.Context, bus.PullRequest) {
	h.once.Do(func() {
		close(h.asking)
		<-h.resumed
	})
}

func (*heldFirstRequest) RequestSent(bus.PullRequest, error) {}

func TestARelayRestartsAgainWhereAnUnconfirmedMessageIsConfirmedMeanwhile(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_confirmed_meanwhile_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	_, confirmedSeq := rig.storeEvent(t, topic)
	confirmed := pullAsAnEndedListener(t, rig, sessionID, confirmedSeq)
	held, heldSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	request := &heldFirstRequest{asking: make(chan struct{}), resumed: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(request.resumed) })
	t.Cleanup(resume)
	rig.deps.consumers.consumers.SetPullObserver(request)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { asked.Add(1); return false })
	rig.relays.setOwned(endlessTerm())

	testwait.Receive(t, "the relay's first pull request after its restart", request.asking)
	if err := confirmed.Ack(); err != nil {
		t.Fatalf("confirm the message at %d: %v", confirmedSeq, err)
	}
	awaitAckState(t, rig.consumers, sessionID, 1, confirmedSeq)
	resume()
	requireFrames(t, standIn.receive(t, 1), held)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the messages back, want twice: the server does not say which of the two was confirmed", times)
	}
}

func TestARelayRestartsAgainWhereAnEndingListenerPulledTheMessagePutBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_pulled_after_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	request := &heldFirstRequest{asking: make(chan struct{}), resumed: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(request.resumed) })
	t.Cleanup(resume)
	rig.deps.consumers.consumers.SetPullObserver(request)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { asked.Add(1); return false })
	rig.relays.setOwned(endlessTerm())

	testwait.Receive(t, "the relay's first pull request after its restart", request.asking)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	resume()

	requireFrames(t, standIn.receive(t, 1), held)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the message back, want 2: another listener pulled it after the first, so only a second brings it before the ack wait of %s has passed", times, bus.SessionConsumerAckWait)
	}
}

func TestARelayRestartsOnceWhereAnUnconfirmedMessageArrivesSlowly(t *testing.T) {
	t.Parallel()
	const size = 256 << 10
	url := testnats.URL(t)
	slow := testnats.StartProxy(t, url, testnats.ProxyRate(2*size))
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, slow.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	sessionID := "ses_relay_slow_arrival_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	first, firstSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, firstSeq)
	large := listenerTestEnvelope(topic, "relay-test-large")
	ack, err := rig.harness.client.JS().Publish(topic, append(marshalListenerEnvelope(t, large), strings.Repeat(" ", size)...))
	if err != nil {
		t.Fatalf("store the large message: %v", err)
	}
	pullAsAnEndedListener(t, rig, sessionID, ack.Sequence)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { asked.Add(1); return false })
	rig.relays.setOwned(endlessTerm())
	requireFrames(t, standIn.receive(t, 2), first, large)
	if times := asked.Load(); times != 1 {
		t.Fatalf("the relay asked the server %d times to put the messages back, want once: the second was on its way", times)
	}
}
