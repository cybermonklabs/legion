package main

import (
	"encoding/json"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSelfHealthMonitorResumesSessionDeliveryWhenItsDurableReturnsBeforeTheRebuildRead(t *testing.T) {
	t.Parallel()
	rig := newRelayRecoveryRig(t, "health-recovery-before-read", "ses_health_recovery_before_read")
	rig.restoreOwnBinding(t)
	rig.answer(t, rig.secondRead, rig.secondReply)
	rebuildRead := rig.nextRead(t, "the rebuild's first durable read after the two unbound answers")
	rig.awaitStoppedRelay(t)
	bound := rig.hubReply(t, rebuildRead, true, rig.ownSubject)
	rig.relay.stall()
	rig.answer(t, rebuildRead, bound)
	rig.listener.WaitForOutput(t, `"msg":"self-health recovered"`)

	item := newEnvelope("agent", contracts.LegacyAgentSubject(rig.sessionID), "after the durable returned before the rebuild read")
	publish(t, rig.publisher, item)
	rig.requireFrame(t, item)
	rig.requireRecoveryStart(t)
}

func TestTheSelfHealthMonitorDoesNotResumeSessionDeliveryAfterAnUnansweredDurableRead(t *testing.T) {
	t.Parallel()
	rig := newRelayRecoveryRig(t, "health-recovery-unanswered", "ses_health_recovery_unanswered")
	rig.answer(t, rig.secondRead, rig.secondReply)
	_ = rig.nextRead(t, "the rebuild's durable read that receives no answer")
	rig.awaitStoppedRelay(t)
	_ = rig.nextRead(t, "the post-rebuild probe that also receives no answer")
	laterTick := rig.nextRead(t, "a later monitor tick after both unanswered reads ended")

	item := newEnvelope("agent", contracts.LegacyAgentSubject(rig.sessionID), "held while the durable read is unknown")
	rig.requireNoDelivery(t, item)

	rig.restoreOwnBinding(t)
	bound := rig.hubReply(t, laterTick, true, rig.ownSubject)
	rig.relay.stall()
	rig.answer(t, laterTick, bound)
	rig.listener.WaitForOutput(t, `"msg":"self-health recovered"`)
	rig.requireFrame(t, item)
	after := newEnvelope("agent", contracts.LegacyAgentSubject(rig.sessionID), "published after the later tick positively confirms this listener's binding")
	publish(t, rig.publisher, after)
	rig.requireFrame(t, after)
	rig.requireRecoveryStart(t)
}

func TestTheSelfHealthMonitorDoesNotResumeSessionDeliveryForAnotherListenersBinding(t *testing.T) {
	t.Parallel()
	rig := newRelayRecoveryRig(t, "health-recovery-other-holder", "ses_health_recovery_other_holder")
	other := relayRigClient(t, rig.url)
	sub := bindBoundDurable(t, other, rig.durable, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if other.SubSubject() == rig.ownSubject {
		t.Fatal("the second listener bound the first listener's subscription subject")
	}
	bindHold := rig.listener.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	rig.answer(t, rig.secondRead, rig.secondReply)
	first := rig.nextRead(t, "the rebuild's first read of the other listener's binding")
	rig.answer(t, first, rig.hubReply(t, first, true, other.SubSubject()))
	second := rig.nextRead(t, "the rebuild's confirming read of the other listener's binding")
	item := newEnvelope("agent", contracts.LegacyAgentSubject(rig.sessionID), "held while another listener owns the durable binding")
	rig.awaitStoppedRelay(t)
	rig.requireNoDelivery(t, item)
	rig.answer(t, second, rig.hubReply(t, second, true, other.SubSubject()))
	rig.listener.Control.AwaitReached(t, rig.lossFrom, bindHold)

	if got := rig.standIn.Frames(); got != 1 {
		t.Fatalf("the session received %d frames after the initial control frame while another listener held the binding, want none", got-1)
	}

	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("release the other listener's binding: %v", err)
	}
	rig.restoreOwnBinding(t)
	rig.relay.stall()
	rig.listener.Control.Release(t, bindHold.ID)
	rig.listener.WaitForOutput(t, `"msg":"self-health recovered"`)
	rig.requireFrame(t, item)
	after := newEnvelope("agent", contracts.LegacyAgentSubject(rig.sessionID), "published after this listener takes its binding back from the other listener")
	publish(t, rig.publisher, after)
	rig.requireFrame(t, after)
	rig.requireRecoveryStart(t)
}

func TestTheSelfHealthMonitorResumesSessionDeliveryOnALaterTickAfterAFailedRebuild(t *testing.T) {
	t.Parallel()
	rig := newRelayRecoveryRig(t, "health-recovery-failed-rebuild", "ses_health_recovery_failed_rebuild")
	rig.answer(t, rig.secondRead, rig.secondReply)
	first := rig.nextRead(t, "the rebuild's first read of the durable that is still unbound")
	rig.answer(t, first, rig.hubReply(t, first, false, ""))
	second := rig.nextRead(t, "the rebuild's confirming read of the durable that is still unbound")
	rig.answer(t, second, rig.hubReply(t, second, false, ""))
	_ = rig.nextRead(t, "the bind attempt's durable lookup that receives no answer")
	rig.awaitStoppedRelay(t)
	rig.listener.WaitForOutput(t, `"msg":"self-health rebuild failed"`, "recreate durable consumer:")
	laterTick := rig.nextRead(t, "the later monitor tick after the failed rebuild")

	rig.restoreOwnBinding(t)
	bound := rig.hubReply(t, laterTick, true, rig.ownSubject)
	rig.relay.stall()
	rig.answer(t, laterTick, bound)
	rig.listener.WaitForOutput(t, `"msg":"self-health recovered"`)

	item := newEnvelope("agent", contracts.LegacyAgentSubject(rig.sessionID), "after a later tick confirms the durable following a failed rebuild")
	publish(t, rig.publisher, item)
	rig.requireFrame(t, item)
	rig.requireRecoveryStart(t)
}

type relayRecoveryRig struct {
	listener    *listenertest.Listener
	relay       *subjectStallRelay
	publisher   *bus.Client
	standIn     *listenertest.StandIn
	url         string
	durable     string
	sessionID   string
	ownSubject  string
	original    natsgo.ConsumerConfig
	secondRead  droppedRequest
	secondReply []byte
	lossFrom    uint64
}

func newRelayRecoveryRig(t *testing.T, machine, sessionID string) *relayRecoveryRig {
	t.Helper()
	url := testnats.URL(t)
	durable := bus.ListenerDurable(machine)
	previous := relayRigClient(t, url)
	previousSub := bindBoundDurable(t, previous, durable, func(msg *natsgo.Msg) { _ = msg.Ack() })
	relay := startSubjectStallRelay(t, url)
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), relay.relayed, machine, true, relayLogOn)
	health := listener.Control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	publisher := connectPublisher(t, url)
	rig := &relayRecoveryRig{
		listener:  listener,
		relay:     relay,
		publisher: publisher,
		standIn:   listenertest.StartStandIn(t, testnats.Connect(t, url), sessionID, listenertest.Done),
		url:       url,
		durable:   durable,
		sessionID: sessionID,
	}
	registerMoveSession(t, listener, sessionID)
	seq := listener.Control.Seq(t)
	listener.Control.Release(t, initialBindHold(t, listener).ID)
	listener.Control.Await(t, seq, "the initial bind to read the previous listener holding the durable", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindHolderRead
	})
	if err := previousSub.Unsubscribe(); err != nil {
		t.Fatalf("release the previous listener's durable binding: %v", err)
	}
	listener.WaitForOutput(t, readyLine)
	listener.Control.AwaitReached(t, 0, health)
	start := awaitLogRecords(t, listener, relayEventStart, map[string]any{"session_id": sessionID}, 1)[0]
	if start["move_kind"] != moveBinding {
		t.Fatalf("the first relay start is %v, want a binding move from the previous listener", start)
	}
	requireProcessMoves(t, listener, 0, 1)
	before := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "before the durable binding is lost")
	publish(t, publisher, before)
	rig.requireFrame(t, before)
	if err := rig.standIn.Flush(testnats.Context(t)); err != nil {
		t.Fatalf("flush the session's completion of the first frame: %v", err)
	}
	awaitDurableState(t, publisher, fixedConsumerName(t, sessionID), 0, 0)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, rig.durable, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the listener's original durable binding: %v", err)
	}
	if !info.PushBound || info.Config.DeliverSubject == "" {
		t.Fatalf("the listener's original durable is not bound: %+v", info)
	}
	rig.original, rig.ownSubject = info.Config, info.Config.DeliverSubject
	recreateListenerDurable(t, publisher, rig.durable)
	relay.stall("$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.durable)
	rig.lossFrom = listener.Control.Seq(t)
	listener.Control.Release(t, health.ID)
	first := rig.nextRead(t, "the health probe's first unbound durable read")
	rig.answer(t, first, rig.hubReply(t, first, false, ""))
	rig.secondRead = rig.nextRead(t, "the health probe's confirming unbound durable read")
	rig.secondReply = rig.hubReply(t, rig.secondRead, false, "")
	return rig
}

func (rig *relayRecoveryRig) nextRead(t *testing.T, what string) droppedRequest {
	t.Helper()
	request := testwait.Next(t, what, &rig.relay.dropped, func(droppedRequest) bool { return true })
	want := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.durable
	if request.subject != want || request.reply == "" {
		t.Fatalf("the intercepted durable read is %+v, want %s with a reply subject", request, want)
	}
	return request
}

func (rig *relayRecoveryRig) hubReply(t *testing.T, request droppedRequest, bound bool, subject string) []byte {
	t.Helper()
	reply, err := rig.publisher.Conn.RequestWithContext(testwait.Context(t), request.subject, nil)
	if err != nil {
		t.Fatalf("read the hub's answer to %s: %v", request.subject, err)
	}
	var info natsgo.ConsumerInfo
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		t.Fatalf("decode the hub's durable answer %s: %v", reply.Data, err)
	}
	if info.Stream != bus.Stream || info.Name != rig.durable || info.PushBound != bound || subject != "" && info.Config.DeliverSubject != subject {
		t.Fatalf("the hub answered %+v, want durable %s on %s, push bound %t, deliver subject %q", info, rig.durable, bus.Stream, bound, subject)
	}
	return reply.Data
}

func (rig *relayRecoveryRig) answer(t *testing.T, request droppedRequest, data []byte) {
	t.Helper()
	if err := rig.publisher.Conn.Publish(request.reply, data); err != nil {
		t.Fatalf("forward the hub's answer to the intercepted durable read: %v", err)
	}
	if err := rig.publisher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the hub's answer to the intercepted durable read: %v", err)
	}
}

func (rig *relayRecoveryRig) restoreOwnBinding(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := rig.publisher.JS().DeleteConsumer(bus.Stream, rig.durable, natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the replaced durable before restoring its original binding: %v", err)
	}
	config := rig.original
	if _, err := rig.publisher.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatalf("restore the durable on this listener's original subscription subject: %v", err)
	}
	testwait.Until(t, "the hub to confirm the durable bound to this listener before its next read is answered", func() (string, bool) {
		info, err := rig.publisher.JS().ConsumerInfo(bus.Stream, rig.durable, natsgo.Context(ctx))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push bound %t, deliver subject %q", info.PushBound, info.Config.DeliverSubject), info.PushBound && info.Config.DeliverSubject == rig.ownSubject
	})
}

func (rig *relayRecoveryRig) awaitStoppedRelay(t *testing.T) {
	t.Helper()
	rig.listener.Control.Await(t, rig.lossFrom, "the session's old relay to finish after losing its durable binding", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventRunExit && event.SessionID == rig.sessionID && event.Reason == "binding_lost"
	})
}

func (rig *relayRecoveryRig) requireNoDelivery(t *testing.T, item contracts.Envelope) {
	t.Helper()
	before := rig.standIn.Frames()
	publish(t, rig.publisher, item)
	seq := rig.listener.Control.Seq(t)
	registerMoveSession(t, rig.listener, rig.sessionID)
	pass := rig.listener.Control.Await(t, seq, "the relay loop to process a registration while this listener has no confirmed binding", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventLoopPass
	})
	if pass.Owned == nil || *pass.Owned {
		t.Fatalf("the relay loop processed the registration with ownership %v, want unowned", pass.Owned)
	}
	if got := rig.standIn.Frames(); got != before {
		t.Fatalf("the session received %d frames while this listener had no confirmed binding, want none", got-before)
	}
}

func (rig *relayRecoveryRig) requireFrame(t *testing.T, want contracts.Envelope) {
	t.Helper()
	frame := rig.standIn.Next(t)
	var got contracts.Envelope
	if err := json.Unmarshal(frame.Msg.Data, &got); err != nil {
		t.Fatalf("decode the session's delivered frame %s: %v", frame.Msg.Data, err)
	}
	if frame.Msg.Subject != bus.DeliverSubject(rig.sessionID) || got.EventID != want.EventID || got.Topic != want.Topic || got.PayloadSummary != want.PayloadSummary {
		t.Fatalf("the session received %s on %s, want event %s on %s with summary %q", frame.Msg.Data, frame.Msg.Subject, want.EventID, bus.DeliverSubject(rig.sessionID), want.PayloadSummary)
	}
}

func (rig *relayRecoveryRig) requireRecoveryStart(t *testing.T) {
	t.Helper()
	starts := awaitLogRecords(t, rig.listener, relayEventStart, map[string]any{"session_id": rig.sessionID}, 2)
	start := starts[len(starts)-1]
	if start["move_kind"] != relayMoveNone {
		t.Fatalf("the recovery's relay start is %v, want no move within the same listener process", start)
	}
	binds := awaitLogRecords(t, rig.listener, relayEventBind, nil, 2)
	if recovered := binds[len(binds)-1]; len(binds) != 2 || recovered["bind_id"] == binds[0]["bind_id"] || recovered["branch"] != bindBranchSame || start["bind_id"] != recovered["bind_id"] {
		t.Fatalf("the relay log holds the bind records %v and the recovery's relay start %v, want the first bind's record and one of the recovery, with branch %s and an id of its own that the start names", binds, start, bindBranchSame)
	}
	requireProcessMoves(t, rig.listener, 0, 1)
}
