package main

// The messages a session receives through its own consumer while its heartbeats take the
// unchanged path.

import (
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMessagesReachASessionAcrossUnchangedHeartbeats relays a session's messages through its own
// consumer while its heartbeats take the unchanged path, each by registerBody's two oracles.
//
// In the first row messages are stored before, between and after two unchanged heartbeats, on a
// topic the session follows and on its own agent subject: each reaches the session once, in stored
// order, the one after the last heartbeat included, with no full registration after the first.
//
// The second row pauses the session's relay while the session cannot answer, as
// TestARegistrationResumesARelayPausedWhileTheSessionCouldNotAnswer builds it, on a relay clock
// only the test moves: the session answers e0, falls silent and leaves e1 unanswered until the
// receipt wait ends, and the relay pauses with its first backoff armed. The row stops there, the
// backoff unmoved, before any probe or restart: the session comes back on a new connection and
// sends an unchanged heartbeat, which ends the pause (sessionRelays.registered), and e1 reaches the
// session while the backoff's timer has still not fired, since nothing moved the clock it is armed
// on. The relay sends e1 again as its probe, on the consumer it has, and the session's answer to
// it takes the restart at the ack floor, which can send e1 once more before the marker.
func TestMessagesReachASessionAcrossUnchangedHeartbeats(t *testing.T) {
	t.Parallel()
	t.Run("messages before, between and after unchanged heartbeats", func(t *testing.T) {
		t.Parallel()
		deliveryRowAcross(t)
	})
	t.Run("a relay paused while the session could not answer", func(t *testing.T) {
		t.Parallel()
		deliveryRowPaused(t)
	})
}

func deliveryRowAcross(t *testing.T) {
	const topic = "notifications.team.delivery"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "delivery", topic)
	agent := contracts.LegacyAgentSubject(s.id)
	standIn := startSessionStandIn(t, c.url, s.id, answerDone)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	full, _ := c.a.registrations(t)

	before, _ := c.a.storeEvent(t, topic)
	c.register(t, s, "the unchanged heartbeat after the first message", wantUnchangedPath)
	between, _ := c.a.storeEvent(t, agent)
	c.register(t, s, "the unchanged heartbeat after the second message", wantUnchangedPath)
	after, _ := c.a.storeEvent(t, topic)

	requireFrames(t, standIn.receive(t, 3), before, between, after)
	c.a.noneThroughMarker(t, standIn, s.id)
	if now, _ := c.a.registrations(t); now != full {
		t.Errorf("the session took %d full registrations after its first while its messages reached it, want none", now-full)
	}
}

// deliveryRowPaused is the second row. The heartbeat's unchanged pass releases the session's lock
// before its answer tells the relay of it (registrationAnswer), and there, in the hook after the
// release (listenerDeps.afterRegistrationUnlock), it publishes a mark on the session-consumer
// connection. The relay's probe reads the consumer only once woken, under the session's lock
// (sessionRelays.probeNATS), on the same connection, so that connection's message order puts the
// heartbeat's consumer reads before the mark and the relay's after it.
func deliveryRowPaused(t *testing.T) {
	unlockMark := "heartbeatdelivery.unlocked." + id.New()
	fake := clocktest.New(time.Unix(0, 0))
	c := newCauseCaseOn(t, testnats.URL(t), causeRigConfig{relayClock: fake}, "$JS.API.>", unlockMark)
	var unlocked causeHook
	// Set before any request reads it; the row arms it through the hook.
	c.a.deps.afterRegistrationUnlock = unlocked.call
	s := newCauseSession(t, "delivery_paused", "notifications.team.delivery")
	agent := contracts.LegacyAgentSubject(s.id)
	gone := startSessionStandIn(t, c.url, s.id, answerDone)
	c.register(t, s, "the first registration", wantFullPath)
	e0, e0Seq := c.a.storeEvent(t, agent)
	requireFrames(t, gone.receive(t, 1), e0)
	awaitAcked(t, c.a.consumers, s.id, e0Seq)
	c.register(t, s, "the heartbeat before the session falls silent", wantUnchangedPath)

	gone.silent.Store(true)
	e1, _ := c.a.storeEvent(t, agent)
	requireFrames(t, gone.receive(t, 1), e1)
	awaitSessionConsumerStored(t, c.a.harness.client.Conn, s.id)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the first pause backoff", backoff)
	paused := fake.Now()

	gone.close()
	returned := startSessionStandIn(t, c.url, s.id, answerDone)
	ctx := testwait.Context(t)
	unlocked.set(func(string) {
		if err := c.a.deps.consumers.consumers.Publish(ctx, &natsgo.Msg{Subject: unlockMark}, nil); err != nil {
			t.Errorf("publish the mark of the heartbeat's lock release: %v", err)
		}
	})
	what := "the unchanged heartbeat of the session back on a new connection while its relay is paused"
	from := c.wire.syncRig(t, c.a.sessionConsumerRig)
	fullBefore, unchangedBefore := c.a.registrations(t)
	recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body), nil)
	fullAfter, unchangedAfter := c.a.registrations(t)
	to := c.wire.syncRig(t, c.a.sessionConsumerRig)
	unlocked.set(nil)
	infos, released, after := 0, false, 0
	for _, subject := range c.wire.log[from:to] {
		switch {
		case subject == unlockMark:
			released = true
		case subject == causeInfoSubject(s.consumer) && released:
			after++
		case subject == causeInfoSubject(s.consumer):
			infos++
		}
	}
	t.Logf("%s (%s): answered %d; envoy_listener_registrations_total full +%d, unchanged +%d; %d CONSUMER.INFO of its consumer before it released the session's lock, and %d after (lock release seen in the window: %t)",
		what, s.id, recorder.Code, fullAfter-fullBefore, unchangedAfter-unchangedBefore, infos, after, released)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s was answered %d %s, want 200", what, recorder.Code, recorder.Body.String())
	}
	if !released {
		t.Fatalf("%s published no mark of its lock's release in its window; the row cannot tell the heartbeat's consumer reads from the relay's", what)
	}
	if fullAfter != fullBefore || unchangedAfter-unchangedBefore != 1 || infos != 0 {
		t.Errorf("%s did not take the unchanged path by both oracles: envoy_listener_registrations_total moved unchanged by %d and full by %d (want unchanged by 1 and full by 0), and the wire carried %d CONSUMER.INFO of %s before it released the session's lock (want none)",
			what, unchangedAfter-unchangedBefore, fullAfter-fullBefore, infos, s.consumer)
	}

	requireFrames(t, returned.receive(t, 1), e1)
	if !fake.Now().Equal(paused) || !fake.Now().Before(backoff) {
		t.Fatalf("the relay clock stands at %s, want it unmoved at %s, before the backoff due at %s", fake.Now(), paused, backoff)
	}
	// The probe's ack is a plain publish the server may not have applied when the restart reads
	// the consumer, and the receipt can start the restart before the done lands at all; e1 then
	// still awaits its ack, so that restart sends it once more, never after the marker.
	marker, _ := c.a.storeEvent(t, agent)
	next := returned.receive(t, 1)[0]
	if next.item.EventID == e1.EventID {
		next = returned.receive(t, 1)[0]
	}
	requireFrames(t, []relayedFrame{next}, marker)
	requireRewinds(t, c.a.relayRig, s.id, "reply")
}
