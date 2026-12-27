package main

import (
	"fmt"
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
	options := listenertest.Options{Binary: binary, NATSURL: uri, MachineID: machine, Token: listenerTestToken, Observe: true, Env: env}
	if held {
		options.Holds = []string{barrierListenerBeforeBind}
	}
	listener := listenertest.Start(t, options)
	if held {
		listener.Control.AwaitReached(t, 0, initialBindHold(t, listener))
	} else {
		listener.WaitForOutput(t, readyLine)
	}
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
	listener.WaitForOutput(t, readyLine)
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

func stopMoveListener(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string) {
	t.Helper()
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	testwait.Until(t, "the server to report the ended process's durable unbound", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t)))
		return fmt.Sprintf("%+v, %v", info, err), err == nil && !info.PushBound
	})
}

// A rolling replacement reads the old process holding the machine's binding before it binds.
// Every relay its first gain starts counts a binding move, including a session registered through
// the replacement before its bind, which the old holder relays meanwhile. A later registration
// starts no gain relay and counts no further move.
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
	c := startMoveListener(t, uri, machine, true)
	c.Control.Release(t, initialBindHold(t, c).ID)
	c.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	registerMoveSession(t, c, before)
	requireFrameOf(t, two, publisher, before, "the old holder relays the replacement's registration")
	requireProcessMoves(t, a, 0, 0)
	stopMoveListener(t, a, publisher, machine)
	c.WaitForOutput(t, readyLine)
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
	d := startMoveListener(t, uri, machine, true)
	afterStart, err := publisher.StreamInfoTime(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	restart := a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: recreated})
	publish(t, publisher, newEnvelope("agent", "notifications.agent."+recreated, "unanswered until the consumer is recreated"))
	first := two.Next(t)
	if probe := two.Next(t); probe.Msg.Reply != first.Msg.Reply {
		t.Fatalf("the second copy came on reply subject %s, want the probe's resend on the first copy's %s", probe.Msg.Reply, first.Msg.Reply)
	}
	a.Control.AwaitReached(t, 0, restart)
	leaveARequestWaiting(t, testnats.Connect(t, uri), recreated)
	a.Control.Release(t, restart.ID)
	if again := two.Next(t); again.Msg.Reply == first.Msg.Reply {
		t.Fatalf("the copy after the probe's answer came on the probe's reply subject %s, want the recreated consumer's", again.Msg.Reply)
	}
	name, _ := bus.SessionConsumerName(recreated)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
	if err != nil || !info.Created.After(afterStart) || info.Delivered.Consumer == 0 {
		t.Fatalf("recreated consumer = %+v, %v; want creation after %s and a delivery", info, err, afterStart)
	}
	stopMoveListener(t, a, publisher, machine)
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
	e := startMoveListener(t, uri, machine, true)
	registerMoveSession(t, e, fresh)
	releaseFirstBind(t, d)
	requireFrameOf(t, one, publisher, older, "the older consumer is a binding move")
	requireFrameOf(t, two, publisher, fresh, "the new undelivered consumer is not a binding move")
	requireProcessMoves(t, d, 0, 1)
	requireProcessMoves(t, e, 0, 0)
}

// A first bind of a replacement counts the older session once. Deleting its durable makes the
// real health monitor lose and rebuild the binding in the same process. The new gain starts a
// new relay, proved by its run-identified request; it counts no second binding move.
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
	d := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false)
	old := d.Control.Await(t, 0, "the first relay's request", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID
	})
	requireProcessMoves(t, d, 0, 1)
	seq := d.Control.Seq(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine)); err != nil {
		t.Fatal(err)
	}
	awaitRelaying(t, d, []bool{true, false, true})
	d.Control.Await(t, seq, "the rebound gain's new relay request", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID && event.RelayID != old.RelayID
	})
	requireFrameOf(t, standIn, publisher, sessionID, "after the same process rebound")
	requireProcessMoves(t, d, 0, 1)
}

// A rebind whose acquisition read another process holding the binding counts a binding move for
// every relay its gain starts, although the process held the binding before. A relays the
// session, which answers done to a frame of A's. Deleting the durable makes A's health monitor
// lose the binding, and listener-before-bind holds A's rebuild while B, whose first bind read A
// holding it, binds, starts the session's relay, counting one binding move, and frames a message
// the session answers done. Released, A's acquisition reads B holding the binding, as A's control
// stream reports before B stops, and listener-before-health-check holds A's next probe until B has
// let the binding go; then A binds again. A's rebind record names branch holder, with B's durable
// as the holder evidence of a read between the test's reads of the server's time around it; A's
// gain start of the session names that bind and move kind binding; and A's binding series rose by
// one with it.
func TestARebindThatFindsAnotherHolderCountsABindingMove(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	const machine, sessionID = "moves-rebind-holder", "ses_moves_rebind_holder"
	durable := bus.ListenerDurable(machine)
	a := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false, relayLogOn)
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, a, sessionID)
	requireFrameOf(t, standIn, publisher, sessionID, "A relays the session")
	b := startMoveListener(t, uri, machine, true, relayLogOn)
	b.Control.Release(t, initialBindHold(t, b).ID)
	b.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	rebind := a.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq := a.Control.Seq(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, durable, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the durable of %s: %v", machine, err)
	}
	a.Control.AwaitReached(t, seq, rebind)
	awaitLogRecords(t, a, relayEventEnd, map[string]any{"session_id": sessionID}, 1)
	b.WaitForOutput(t, readyLine)
	bBind := awaitLogRecords(t, b, relayEventBind, nil, 1)[0]
	bStart := awaitLogRecords(t, b, relayEventStart, map[string]any{"session_id": sessionID}, 1)[0]
	requireGainStart(t, bStart, bBind["bind_id"], nil, true)
	requireFrameOf(t, standIn, publisher, sessionID, "B relays the session")
	requireProcessMoves(t, b, 0, 1)
	held := awaitDurableInfo(t, publisher, durable, true)
	if held.Config.DeliverSubject != bBind["deliver_subject"] {
		t.Fatalf("the durable B holds delivers to %s, and B's bind record names %v", held.Config.DeliverSubject, bBind["deliver_subject"])
	}
	requireProcessMoves(t, a, 0, 0)
	probe := a.Control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	readFrom := serverNow(t, publisher)
	seq = a.Control.Seq(t)
	a.Control.Release(t, rebind.ID)
	a.Control.Await(t, seq, "A's acquisition to read B holding the binding", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindHolderRead && event.Acquisition == 2
	})
	readTo := serverNow(t, publisher)
	a.Control.AwaitReached(t, seq, probe)
	stopMoveListener(t, b, publisher, machine)
	a.Control.Release(t, probe.ID)
	aRebind := awaitLogRecords(t, a, relayEventBind, nil, 2)[1]
	requireLiveBindRecord(t, aRebind, bindBranchHolder, held, time.Time{}, time.Time{}, readFrom, readTo, bindReadConsumerInfo)
	aStart := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": sessionID, "bind_id": aRebind["bind_id"]}, 1)[0]
	requireGainStart(t, aStart, aRebind["bind_id"], nil, true)
	requireProcessMoves(t, a, 0, 1)
}

// The docs window holder-never-relayed, a false binding move the estimate counts on purpose. A
// relays the session, which answers done to a frame of A's. Deleting the durable makes A's health
// monitor lose the binding, and listener-before-bind holds A's rebuild while B binds with
// listener-before-ownership-drain holding its relay loop, so its gain starts no relay. Released,
// A's acquisition reads B holding the binding, and listener-before-health-check holds A's next
// probe until B has ended. B ends by SIGKILL rather than SIGTERM: a stop releases every hold of the
// observation build, and the loop could then start the session's relay before B's relays stop. B's
// control stream holds no gain start or pull request of the session, its relay log no relay_start
// of it, and its series no move. A binds again: its rebind record names branch holder, and its gain
// start of the session, whose consumer is still the one A created and delivered from, counts a
// binding move, although the session's previous relay was A's own.
func TestARebindToAHolderThatNeverRelayedTheSessionCountsAFalseBindingMove(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	const machine, sessionID = "moves-never-relayed", "ses_moves_never_relayed"
	durable := bus.ListenerDurable(machine)
	a := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false, relayLogOn)
	publisher := connectPublisher(t, uri)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	registerMoveSession(t, a, sessionID)
	requireFrameOf(t, standIn, publisher, sessionID, "A relays the session")
	b := startMoveListener(t, uri, machine, true, relayLogOn)
	loop := b.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	b.Control.Release(t, initialBindHold(t, b).ID)
	b.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	rebind := a.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq := a.Control.Seq(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, durable, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the durable of %s: %v", machine, err)
	}
	a.Control.AwaitReached(t, seq, rebind)
	awaitLogRecords(t, a, relayEventEnd, map[string]any{"session_id": sessionID}, 1)
	b.WaitForOutput(t, readyLine)
	awaitRelaying(t, b, []bool{true})
	b.Control.AwaitReached(t, 0, loop)
	bBind := awaitLogRecords(t, b, relayEventBind, nil, 1)[0]
	held := awaitDurableInfo(t, publisher, durable, true)
	if held.Config.DeliverSubject != bBind["deliver_subject"] {
		t.Fatalf("the durable B holds delivers to %s, and B's bind record names %v", held.Config.DeliverSubject, bBind["deliver_subject"])
	}
	requireProcessMoves(t, a, 0, 0)
	probe := a.Control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	readFrom := serverNow(t, publisher)
	seq = a.Control.Seq(t)
	a.Control.Release(t, rebind.ID)
	a.Control.Await(t, seq, "A's acquisition to read B holding the binding", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindHolderRead && event.Acquisition == 2
	})
	readTo := serverNow(t, publisher)
	a.Control.AwaitReached(t, seq, probe)
	prior := sessionConsumerInfo(t, publisher, sessionID)
	for _, event := range b.Control.Events(t, 0) {
		if event.Kind == listenertest.EventGainStart || (event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID) {
			t.Fatalf("B's relay loop, held since before its bind, started its gain or relayed the session: %+v", event)
		}
	}
	requireProcessMoves(t, b, 0, 0)
	b.Signal(t, syscall.SIGKILL)
	b.WaitExit(t, "SIGKILL")
	awaitDurableInfo(t, publisher, durable, false)
	if starts := listenerRecords(b, relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 0 {
		t.Fatalf("B, whose relay loop was held from its bind to its end, started the session's relay: %v", starts)
	}
	a.Control.Release(t, probe.ID)
	aRebind := awaitLogRecords(t, a, relayEventBind, nil, 2)[1]
	requireLiveBindRecord(t, aRebind, bindBranchHolder, held, time.Time{}, time.Time{}, readFrom, readTo, bindReadConsumerInfo)
	aStart := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": sessionID, "bind_id": aRebind["bind_id"]}, 1)[0]
	requireGainStart(t, aStart, aRebind["bind_id"], prior, true)
	requireProcessMoves(t, a, 0, 1)
}
