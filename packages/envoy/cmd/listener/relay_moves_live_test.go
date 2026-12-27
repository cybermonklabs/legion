package main

import (
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pacedHealthInterval = time.Second
	pacedSessionAckWait = 12 * time.Second
	pacedPullExpires    = 6 * time.Second
)

func moveListenerBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{"main.storeRequestWaitBuild=150s"}})
}

func fastHealthMoveListenerBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{"main.storeRequestWaitBuild=150s", "main.selfHealthIntervalBuild=250ms"}})
}

func pacedMoveListenerBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s",
		"main.selfHealthIntervalBuild=" + pacedHealthInterval.String(),
		"main.sessionAckWaitBuild=" + pacedSessionAckWait.String(),
		"main.sessionPullExpiresBuild=" + pacedPullExpires.String(),
	}})
}

func pacedPullListenerBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s",
		"main.sessionAckWaitBuild=1h",
		"main.sessionPullExpiresBuild=" + pacedPullExpires.String(),
	}})
}

func startMoveListener(t *testing.T, uri, machine string, held bool, env ...string) *listenertest.Listener {
	t.Helper()
	return startMoveListenerOf(t, moveListenerBinary(t), uri, machine, held, env...)
}

func startMoveListenerOf(t *testing.T, binary, uri, machine string, held bool, env ...string) *listenertest.Listener {
	t.Helper()
	listener := launchMoveListenerOf(t, binary, uri, machine, held, env...)
	if held {
		listener.Control.AwaitReached(t, 0, initialBindHold(t, listener))
	} else {
		awaitRelaying(t, listener, []bool{true})
		gain := listener.Control.Await(t, 0, "the listener's initial relay gain", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventGainStart
		})
		listener.Control.Await(t, gain.Seq, "the initial gain pass to finish", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventLoopPass && event.Owned != nil && *event.Owned
		})
	}
	return listener
}

func launchMoveListener(t *testing.T, uri, machine string, held bool, env ...string) *listenertest.Listener {
	t.Helper()
	return launchMoveListenerOf(t, moveListenerBinary(t), uri, machine, held, env...)
}

func launchMoveListenerOf(t *testing.T, binary, uri, machine string, held bool, env ...string) *listenertest.Listener {
	t.Helper()
	options := listenertest.Options{Binary: binary, NATSURL: uri, MachineID: machine, Token: listenerTestToken, Observe: true, Env: env}
	if held {
		options.Holds = []string{barrierListenerBeforeBind}
	}
	listener := listenertest.Start(t, options)
	listener.WaitForOutput(t, readyLine)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s on port %d:\n%s", machine, listener.Port, listener.Output.String())
		}
	})
	return listener
}

func initialBindHold(t *testing.T, listener *listenertest.Listener) listenertest.Hold {
	t.Helper()
	for _, hold := range listener.Control.Holds(t) {
		if hold.Barrier == barrierListenerBeforeBind {
			return hold
		}
	}
	t.Fatal("the listener has no initial bind hold")
	return listenertest.Hold{}
}

func releaseFirstBind(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	listener.Control.Release(t, initialBindHold(t, listener).ID)
	awaitRelaying(t, listener, []bool{true})
}

func registerMoveSession(t *testing.T, listener *listenertest.Listener, sessionID string) {
	t.Helper()
	registerAsTheClientDoes(t, listener.Port, consumerRegistration(sessionID, "epoch-1"))
}

func requireProcessMoves(t *testing.T, listener *listenertest.Listener, machine, binding float64) {
	t.Helper()
	text := processMetrics(listener.Port)(t)
	for kind, want := range map[string]float64{moveMachine: machine, moveBinding: binding, "other": 0} {
		if got, exists := bodySeriesValue(text, moveSeries(kind)); !exists || got != want {
			t.Errorf("listener on port %d: %s = %g (served %t), want %g", listener.Port, moveSeries(kind), got, exists, want)
		}
	}
}

func stopMoveListener(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string) *natsgo.ConsumerInfo {
	t.Helper()
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	return awaitDurableInfo(t, publisher, bus.ListenerDurable(machine), false)
}

func requireStandbyBeforeBind(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	if hold := initialBindHold(t, listener); len(hold.Reached) != 0 {
		t.Fatalf("the standby reached its first bind while the active listener still held the lease: %+v", hold.Reached)
	}
	for _, event := range listener.Control.Events(t, 0) {
		if event.Kind == listenertest.EventGainStart || event.Kind == listenertest.EventPullRequest ||
			event.Kind == listenertest.EventBindHolderRead || event.Barrier == barrierListenerBeforeBind {
			t.Fatalf("the standby read the durable or relayed while the active listener still held the lease: %+v", event)
		}
	}
}

// A push subscriber without a lease can provide holder evidence; a lease-gated standby cannot.
func bindWithoutReceiveLease(t *testing.T, publisher *bus.Client, machine string) (*natsgo.Subscription, *natsgo.ConsumerInfo) {
	t.Helper()
	durable := bus.ListenerDurable(machine)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read %s before binding it without the receive lease: %v", durable, err)
	}
	binding, err := publisher.JS().Subscribe(info.Config.FilterSubject, func(msg *natsgo.Msg) { _ = msg.Ack() }, natsgo.Bind(bus.Stream, durable), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind %s without the receive lease: %v", durable, err)
	}
	return binding, awaitDurableInfo(t, publisher, durable, true)
}

func releaseBindAfterHolderRead(t *testing.T, listener *listenertest.Listener, hold listenertest.Hold, binding *natsgo.Subscription, acquisition uint64) {
	t.Helper()
	seq := listener.Control.Seq(t)
	listener.Control.Release(t, hold.ID)
	listener.Control.Await(t, seq, "the lease holder to read the push binding", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindHolderRead && event.Acquisition == acquisition
	})
	if err := binding.Unsubscribe(); err != nil {
		t.Fatalf("release the binding without a receive lease: %v", err)
	}
}

func cutMoveLease(t *testing.T, relay *listenerRelay, instance string) func() {
	t.Helper()
	heal := relay.cutConnection("envoy-listener-lease " + instance)
	t.Cleanup(heal)
	return heal
}

func awaitMoveTermLoss(t *testing.T, listener *listenertest.Listener, after uint64) {
	t.Helper()
	awaitRelaying(t, listener, []bool{true, false})
	listener.Control.Await(t, after, "the old receive term to stop its relays", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventStopAll && event.Reason == "term_ended"
	})
}

// The active process relays a standby's registration. On taking the lease the standby reads a
// live push binding and counts both gain starts, but does not count a later registration.
func TestARunTheBindingGainStartsCountsABindingMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, first, before, later = "moves-holder", "ses_moves_holder_first", "ses_moves_holder_before", "ses_moves_holder_later"
	a := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	one := listenertest.StartStandIn(t, testnats.Connect(t, uri), first, listenertest.Done)
	two := listenertest.StartStandIn(t, testnats.Connect(t, uri), before, listenertest.Done)
	three := listenertest.StartStandIn(t, testnats.Connect(t, uri), later, listenertest.Done)
	registerMoveSession(t, a, first)
	requireFrameOf(t, one, publisher, first, "the original holder relays the first session")
	c := launchMoveListener(t, uri, machine, true)
	registerMoveSession(t, c, before)
	requireFrameOf(t, two, publisher, before, "the old holder relays the replacement's registration")
	requireStandbyBeforeBind(t, c)
	requireProcessMoves(t, a, 0, 0)
	stopMoveListener(t, a, publisher, machine)
	hold := initialBindHold(t, c)
	c.Control.AwaitReached(t, 0, hold)
	binding, _ := bindWithoutReceiveLease(t, publisher, machine)
	releaseBindAfterHolderRead(t, c, hold, binding, 1)
	awaitRelaying(t, c, []bool{true})
	requireFrameOf(t, one, publisher, first, "the replacement relays the first session")
	requireFrameOf(t, two, publisher, before, "the replacement relays its pre-bind registration")
	requireProcessMoves(t, c, 0, 2)
	registerMoveSession(t, c, later)
	requireFrameOf(t, three, publisher, later, "a later registration is not a binding move")
	requireProcessMoves(t, c, 0, 2)
}

// With no holder seen, a first bind counts the earlier process's sessions by their consumers:
// an older consumer and one recreated after the new process started but already delivered from.
// The recreation follows an unanswered frame, its receipt pause, the session's received alone to
// the pause's probe, which leaves the frame awaiting its acknowledgement, and RestartAtFloor; the
// copy after the recreation is answered done. No count of copies is asserted.
func TestAFirstBindWithNoHolderCountsTheSessionsAnEndedProcessRelayed(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, older, recreated = "moves-ended", "ses_moves_ended_older", "ses_moves_ended_recreated"
	a := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	one := listenertest.StartStandIn(t, testnats.Connect(t, uri), older, listenertest.Done)
	two := listenertest.StartStandIn(t, testnats.Connect(t, uri), recreated, func(frame listenertest.Frame) []string {
		switch frame.Number {
		case 1:
			return nil
		case 2:
			return []string{bus.RelayReplyReceived}
		}
		return listenertest.Done(frame)
	})
	registerMoveSession(t, a, older)
	registerMoveSession(t, a, recreated)
	a.Control.Await(t, 0, "the older session's relay to start pulling without a delivery", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == older
	})
	olderName, _ := bus.SessionConsumerName(older)
	olderInfo, err := publisher.JS().ConsumerInfo(bus.Stream, olderName)
	if err != nil || olderInfo.Delivered.Consumer != 0 {
		t.Fatalf("older consumer = %+v, %v; want no delivery so creation alone must count its move", olderInfo, err)
	}
	d := launchMoveListener(t, uri, machine, true)
	afterStart, err := publisher.StreamInfoTime(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	publish(t, publisher, newEnvelope("agent", "notifications.agent."+recreated, "unanswered until the consumer is recreated"))
	first := two.Next(t)
	if probe := two.Next(t); probe.Msg.Reply != first.Msg.Reply {
		t.Fatalf("the second copy came on reply subject %s, want the probe's resend on the first copy's %s", probe.Msg.Reply, first.Msg.Reply)
	}
	if again := two.Next(t); again.Msg.Reply == first.Msg.Reply {
		t.Fatalf("the copy after the probe's answer came on the probe's reply subject %s, want the recreated consumer's", again.Msg.Reply)
	}
	name, _ := bus.SessionConsumerName(recreated)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
	if err != nil || !info.Created.After(afterStart) || info.Delivered.Consumer == 0 {
		t.Fatalf("recreated consumer = %+v, %v; want creation after %s and a delivery", info, err, afterStart)
	}
	requireStandbyBeforeBind(t, d)
	stopMoveListener(t, a, publisher, machine)
	d.Control.AwaitReached(t, 0, initialBindHold(t, d))
	releaseFirstBind(t, d)
	requireFrameOf(t, one, publisher, older, "the first gain relays the older consumer")
	requireFrameOf(t, two, publisher, recreated, "the first gain relays the newer delivered consumer")
	requireProcessMoves(t, d, 0, 2)
}

// A reconnect while the new process's first bind is held preserves the older session's consumer.
// With no holder seen at the bind, its earlier creation still counts one binding move.
func TestAnOlderSessionThatReconnectsBeforeTheFirstBindCountsAMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, sessionID = "moves-reconnect", "ses_moves_reconnect"
	a := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, a, sessionID)
	requireFrameOf(t, standIn, publisher, sessionID, "before the original process ends")
	stopMoveListener(t, a, publisher, machine)
	name, _ := bus.SessionConsumerName(sessionID)
	before, err := publisher.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatal(err)
	}
	d := startMoveListener(t, uri, machine, true)
	registerMoveSession(t, d, sessionID)
	after, err := publisher.JS().ConsumerInfo(bus.Stream, name)
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("reconnected consumer = %+v, %v; want creation %s preserved", after, err, before.Created)
	}
	releaseFirstBind(t, d)
	requireFrameOf(t, standIn, publisher, sessionID, "the reconnect's older consumer counts a move")
	requireProcessMoves(t, d, 0, 1)
}

// Two processes start unbound after an earlier holder ended. A new session registered at the
// second has a consumer newer than the first process's start, with no deliveries; the first
// process's first bind sees no holder and counts no move for it. The earlier session is a positive
// control: its older consumer counts one move.
func TestANewSessionOfASecondUnboundProcessCountsNoMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, older, fresh = "moves-unbound", "ses_moves_unbound_older", "ses_moves_unbound_new"
	a := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	one := listenertest.StartStandIn(t, testnats.Connect(t, uri), older, listenertest.Done)
	two := listenertest.StartStandIn(t, testnats.Connect(t, uri), fresh, listenertest.Done)
	registerMoveSession(t, a, older)
	requireFrameOf(t, one, publisher, older, "the earlier process relays the older session")
	stopMoveListener(t, a, publisher, machine)
	d := startMoveListener(t, uri, machine, true)
	afterStart := serverNow(t, publisher)
	e := launchMoveListener(t, uri, machine, true)
	registerMoveSession(t, e, fresh)
	requireStandbyBeforeBind(t, e)
	freshInfo := sessionConsumerInfo(t, publisher, fresh)
	if !freshInfo.Created.After(afterStart) || freshInfo.Delivered.Consumer != 0 {
		t.Fatalf("fresh consumer created at %s with %d deliveries, want creation after %s and no deliveries before D's first bind", freshInfo.Created, freshInfo.Delivered.Consumer, afterStart)
	}
	releaseFirstBind(t, d)
	requireFrameOf(t, one, publisher, older, "the older consumer is a binding move")
	requireFrameOf(t, two, publisher, fresh, "the new undelivered consumer is not a binding move")
	requireProcessMoves(t, d, 0, 1)
	requireProcessMoves(t, e, 0, 0)
}

// Rebuilding the durable within the replacement's lease term records a new bind, not a new relay
// or a second binding move.
func TestASameProcessRebindCountsNoBindingMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, sessionID = "moves-rebind", "ses_moves_rebind"
	a := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, a, sessionID)
	requireFrameOf(t, standIn, publisher, sessionID, "before the original process ends")
	stopMoveListener(t, a, publisher, machine)
	d := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false, relayLogOn)
	old := awaitRelayPull(t, d, 0, sessionID)
	firstBind := awaitLogRecords(t, d, relayEventBind, nil, 1)[0]
	requireProcessMoves(t, d, 0, 1)
	seq := d.Control.Seq(t)
	rebindItself(t, d, publisher, machine, firstBind)
	requireFrameOf(t, standIn, publisher, sessionID, "after the same process rebound")
	for _, event := range d.Control.Events(t, seq) {
		if event.SessionID == sessionID && event.Kind == listenertest.EventRunExit && event.RunID == old.RunID {
			t.Fatalf("the relay run %s exited during an in-term rebind: %+v", old.RunID, event)
		}
	}
	if starts := listenerRecords(d, relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 1 ||
		starts[0]["relay_id"] != old.RelayID || starts[0]["run_id"] != old.RunID {
		t.Fatalf("in-term rebind wrote relay starts %v, want only the existing relay %s and run %s", starts, old.RelayID, old.RunID)
	}
	requireNoNewRelayGain(t, d, seq)
	requireProcessMoves(t, d, 0, 1)
}

// A bind after an actual lease handover can count a move even if the process owned the lease
// earlier. The live push binding that A reads on its return has no lease of its own.
func TestARebindThatFindsAnotherHolderCountsABindingMove(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	const machine, sessionID = "moves-rebind-holder", "ses_moves_rebind_holder"
	durable := bus.ListenerDurable(machine)
	proxy := startListenerRelay(t, uri)
	a := startMoveListener(t, proxy.relayed, machine, false, relayLogOn, "ENVOY_INSTANCE_ID=move-a")
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, a, sessionID)
	requireFrameOf(t, standIn, publisher, sessionID, "A relays the session")
	b := launchMoveListener(t, uri, machine, true, relayLogOn)
	requireStandbyBeforeBind(t, b)
	seq := a.Control.Seq(t)
	heal := cutMoveLease(t, proxy, "move-a")
	awaitMoveTermLoss(t, a, seq)
	awaitLogRecords(t, a, relayEventEnd, map[string]any{"session_id": sessionID, "cause": "binding_lost"}, 1)
	b.Control.AwaitReached(t, 0, initialBindHold(t, b))
	releaseFirstBind(t, b)
	bBind := awaitLogRecords(t, b, relayEventBind, nil, 1)[0]
	bStart := awaitLogRecords(t, b, relayEventStart, map[string]any{"session_id": sessionID}, 1)[0]
	requireGainStart(t, bStart, bBind["bind_id"], nil, true)
	requireFrameOf(t, standIn, publisher, sessionID, "B relays the session")
	requireProcessMoves(t, b, 0, 1)
	bHeld := awaitDurableInfo(t, publisher, durable, true)
	if bHeld.Config.DeliverSubject != bBind["deliver_subject"] {
		t.Fatalf("B's live push binding delivers to %s, but its bind record names %v", bHeld.Config.DeliverSubject, bBind["deliver_subject"])
	}
	requireProcessMoves(t, a, 0, 0)
	stopMoveListener(t, b, publisher, machine)
	aRebind := returnMoveLease(t, a, publisher, machine, bHeld, heal)
	aStart := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": sessionID, "bind_id": aRebind["bind_id"]}, 1)[0]
	requireGainStart(t, aStart, aRebind["bind_id"], nil, true)
	requireFrameOf(t, standIn, publisher, sessionID, "A relays again in its next lease term")
	requireProcessMoves(t, a, 0, 1)
}

// B owns the lease between A's terms but never relays. A's return reads B's durable bound by a
// subscriber without a lease, so the estimate still counts a move even though A last relayed it.
func TestARebindToAHolderThatNeverRelayedTheSessionCountsAFalseBindingMove(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	const machine, sessionID = "moves-never-relayed", "ses_moves_never_relayed"
	durable := bus.ListenerDurable(machine)
	proxy := startListenerRelay(t, uri)
	a := startMoveListener(t, proxy.relayed, machine, false, relayLogOn, "ENVOY_INSTANCE_ID=never-relayed-a")
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, a, sessionID)
	requireFrameOf(t, standIn, publisher, sessionID, "A relays the session")
	b := launchMoveListener(t, uri, machine, true, relayLogOn)
	loop := b.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	requireStandbyBeforeBind(t, b)
	seq := a.Control.Seq(t)
	heal := cutMoveLease(t, proxy, "never-relayed-a")
	awaitMoveTermLoss(t, a, seq)
	awaitLogRecords(t, a, relayEventEnd, map[string]any{"session_id": sessionID, "cause": "binding_lost"}, 1)
	b.Control.AwaitReached(t, 0, initialBindHold(t, b))
	releaseFirstBind(t, b)
	b.Control.AwaitReached(t, 0, loop)
	bBind := awaitLogRecords(t, b, relayEventBind, nil, 1)[0]
	held := awaitDurableInfo(t, publisher, durable, true)
	if held.Config.DeliverSubject != bBind["deliver_subject"] {
		t.Fatalf("the durable B holds delivers to %s, and B's bind record names %v", held.Config.DeliverSubject, bBind["deliver_subject"])
	}
	requireProcessMoves(t, a, 0, 0)
	awaitSessionConsumerStored(t, publisher.Conn, sessionID)
	prior := sessionConsumerInfo(t, publisher, sessionID)
	for _, event := range b.Control.Events(t, 0) {
		if event.Kind == listenertest.EventGainStart || (event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID) {
			t.Fatalf("B's relay loop, held since before its bind, started its gain or relayed the session: %+v", event)
		}
	}
	requireProcessMoves(t, b, 0, 0)
	// Graceful shutdown releases observation holds and could let B start relaying.
	b.Signal(t, syscall.SIGKILL)
	b.WaitExit(t, "SIGKILL")
	awaitDurableInfo(t, publisher, durable, false)
	if starts := listenerRecords(b, relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 0 {
		t.Fatalf("B, whose relay loop was held from its bind to its end, started the session's relay: %v", starts)
	}
	aRebind := returnMoveLease(t, a, publisher, machine, held, heal)
	aStart := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": sessionID, "bind_id": aRebind["bind_id"]}, 1)[0]
	requireGainStart(t, aStart, aRebind["bind_id"], prior, true)
	requireFrameOf(t, standIn, publisher, sessionID, "A relays again without B having relayed")
	requireProcessMoves(t, a, 0, 1)
}

func returnMoveLease(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string, previous *natsgo.ConsumerInfo, heal func()) map[string]any {
	t.Helper()
	binding, held := bindWithoutReceiveLease(t, publisher, machine)
	if held.Config.DeliverSubject != previous.Config.DeliverSubject || !held.Created.Equal(previous.Created) {
		t.Fatalf("the subscriber without a receive lease bound %+v, want the intervening process's durable %+v", held, previous)
	}
	hold := listener.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	heal()
	listener.Control.AwaitReached(t, seq, hold)
	readFrom := serverNow(t, publisher)
	releaseBindAfterHolderRead(t, listener, hold, binding, 2)
	rebind := awaitLogRecords(t, listener, relayEventBind, nil, 2)[1]
	requireLiveBindRecord(t, rebind, bindBranchHolder, held, time.Time{}, time.Time{}, readFrom, serverNow(t, publisher), bindReadConsumerInfo)
	awaitRelaying(t, listener, []bool{true, false, true})
	return rebind
}
