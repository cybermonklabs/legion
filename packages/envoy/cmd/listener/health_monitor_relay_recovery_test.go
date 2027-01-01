package main

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestASessionKeepsItsRelayWhileTheMonitorRepairsTheDurableAfterAnUnansweredRead(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, sessionID = "health-recovery-unanswered", "ses_health_recovery_unanswered"
	durable := bus.ListenerDurable(machine)
	readSubject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable
	relay := startSubjectStallRelay(t, uri)
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), relay.relayed, machine, false, relayLogOn)
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, listener, sessionID)
	before := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "before the durable is recreated")
	publish(t, publisher, before)
	requireSessionFrame(t, standIn, sessionID, before)
	start := awaitLogRecords(t, listener, relayEventStart, map[string]any{"session_id": sessionID}, 1)[0]

	health := listener.Control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	listener.Control.AwaitReached(t, 0, health)
	lossFrom := listener.Control.Seq(t)
	recreateListenerDurable(t, publisher, durable)
	lost := awaitDurableInfo(t, publisher, durable, false)
	rebind := listener.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	listener.Control.Release(t, health.ID)
	listener.Control.AwaitReached(t, lossFrom, rebind)

	health = listener.Control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	relay.stallFirst(1+len(durableReadRepeatsAfter), readSubject)
	listener.Control.Release(t, rebind.ID)
	unanswered := testwait.Next(t, "the rebind's durable read to be kept from the server", &relay.dropped, func(droppedRequest) bool { return true })
	if unanswered.subject != readSubject || unanswered.reply == "" {
		t.Fatalf("the relay kept %+v from the server, want a read of %s that names a reply subject", unanswered, readSubject)
	}
	listener.WaitForOutput(t, `"msg":"self-health rebuild failed"`, "resubscribe the durable consumer: read the durable consumer: ")
	listener.Control.AwaitReached(t, lossFrom, health)

	requireOwnedRelayPass(t, listener, sessionID)
	during := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "while the durable is unbound after its unanswered read")
	publish(t, publisher, during)
	requireSessionFrame(t, standIn, sessionID, during)
	awaitDurable(t, publisher, durable, "the unrepaired durable to hold, undelivered, the message the session received", func(info *natsgo.ConsumerInfo) bool {
		return !info.PushBound && info.Created.Equal(lost.Created) && info.NumPending > 0
	})
	if repairs := linesIn(listener.Output.String(), "durable resubscribed", nil); len(repairs) != 0 {
		t.Fatalf("the monitor repaired the durable before its next health check was released: %v", repairs)
	}

	listener.Control.Release(t, health.ID)
	listener.WaitForOutput(t, `"msg":"durable resubscribed"`)
	repaired := awaitDurableInfo(t, publisher, durable, true)
	if repaired.Config.DeliverSubject != lost.Config.DeliverSubject || !repaired.Created.Equal(lost.Created) {
		t.Fatalf("after the repair the durable created %s delivers to %s, want the recreated one, created %s, bound on %s",
			repaired.Created, repaired.Config.DeliverSubject, lost.Created, lost.Config.DeliverSubject)
	}
	requireOwnedRelayPass(t, listener, sessionID)
	after := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "after the monitor repaired the durable")
	publish(t, publisher, after)
	requireSessionFrame(t, standIn, sessionID, after)
	last := streamLastSeq(t, publisher)
	awaitDurable(t, publisher, durable, "the repaired durable to deliver both messages to the listener", func(info *natsgo.ConsumerInfo) bool {
		return info.PushBound && info.Delivered.Stream >= last
	})

	requireNoNewRelayGain(t, listener, lossFrom)
	for _, event := range listener.Control.Events(t, lossFrom) {
		if event.Kind == listenertest.EventRunExit && event.SessionID == sessionID {
			t.Fatalf("the session's relay run ended during the loss or its repair: %+v", event)
		}
	}
	if starts := listenerRecords(listener, relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 1 ||
		starts[0]["relay_id"] != start["relay_id"] || starts[0]["run_id"] != start["run_id"] {
		t.Fatalf("the session's relay starts are %v, want only the one from before the loss, %v", starts, start)
	}
	if binds := awaitLogRecords(t, listener, relayEventBind, nil, 2); len(binds) != 2 || binds[1]["bind_id"] == binds[0]["bind_id"] ||
		binds[1]["branch"] != bindBranchSame || binds[1]["deliver_subject"] != repaired.Config.DeliverSubject {
		t.Fatalf("the relay log holds the bind records %v, want the first bind's and one of the repair, with branch %s, an id of its own and the subject %s", binds, bindBranchSame, repaired.Config.DeliverSubject)
	}
	if terms := linesIn(listener.Output.String(), "durable receiving", nil); len(terms) != 1 {
		t.Fatalf("the listener began receiving the durable %d times, want one receive term across the loss and its repair: %v", len(terms), terms)
	}
}

func requireOwnedRelayPass(t *testing.T, listener *listenertest.Listener, sessionID string) {
	t.Helper()
	seq := listener.Control.Seq(t)
	registerMoveSession(t, listener, sessionID)
	pass := listener.Control.Await(t, seq, "the relay loop to process "+sessionID+"'s registration", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventLoopPass
	})
	if pass.Owned == nil || !*pass.Owned {
		t.Fatalf("the relay loop's pass is %+v, want it to own the machine's session relays", pass)
	}
}

func requireSessionFrame(t *testing.T, standIn *listenertest.StandIn, sessionID string, want contracts.Envelope) {
	t.Helper()
	frame := standIn.Next(t)
	var got contracts.Envelope
	if err := json.Unmarshal(frame.Msg.Data, &got); err != nil {
		t.Fatalf("decode the session's delivered frame %s: %v", frame.Msg.Data, err)
	}
	if frame.Msg.Subject != bus.DeliverSubject(sessionID) || got.EventID != want.EventID || got.Topic != want.Topic || got.PayloadSummary != want.PayloadSummary {
		t.Fatalf("the session received %s on %s, want event %s on %s with summary %q", frame.Msg.Data, frame.Msg.Subject, want.EventID, bus.DeliverSubject(sessionID), want.PayloadSummary)
	}
}
