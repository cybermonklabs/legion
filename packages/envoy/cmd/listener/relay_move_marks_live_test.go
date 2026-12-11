package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows below hold the machine mark's rule (relayMoveMarks, docs/architecture.md, "Moves") in
// real listener processes of the observation build on a NATS server of their own: a mark is pending
// while its registration's entry write is in flight, a change the session cache applies or a write
// that has taken effect stamps it with the process's bind epoch, and a relay's first start takes a
// pending mark or one of the current epoch and drops any other. Each row reads the moves series of
// /metrics once the start it is about has sent its first pull request, which comes after the start
// counted its move, and each listener counts the rows' sessions alone, so the series' values are
// the starts' counts.

// registeredOn writes sessionID's entry in consumer delivery as a listener of machine writes it,
// through registrar, and waits until each of listeners lists the session through machine.
func registeredOn(t *testing.T, registrar *session.SessionRegistry, sessionID, machine string, listeners ...*listenertest.Listener) {
	t.Helper()
	if err := registrar.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: machine, Delivery: session.DeliveryConsumer, Epoch: "epoch-0", Projects: []string{}}); err != nil {
		t.Fatalf("register %s through %s: %v", sessionID, machine, err)
	}
	for _, listener := range listeners {
		(&listenerProcess{Process: listener.Process, port: listener.Port}).awaitSessionMachine(t, sessionID, machine)
	}
}

// moveRegistrar is the test's own session registry, on publisher's connection, through which a row
// writes an entry as a listener of another machine does (registeredOn).
func moveRegistrar(t *testing.T, publisher *bus.Client) *session.SessionRegistry {
	t.Helper()
	registrar, err := session.OpenSessionRegistry(t.Context(), publisher.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the test's session registry: %v", err)
	}
	t.Cleanup(registrar.StopWatch)
	return registrar
}

// awaitRelayPull is listener's first pull request of a relay of sessionID after the event numbered
// after: the relay's first start has judged and counted its move by then.
func awaitRelayPull(t *testing.T, listener *listenertest.Listener, after uint64, sessionID string) listenertest.Event {
	t.Helper()
	return listener.Control.Await(t, after, sessionID+"'s relay to start and pull", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID
	})
}

// heldRegistration is the answer of a registration a barrier holds, which the row sends on a
// goroutine of its own (registerBehind).
type heldRegistration struct {
	status int
	body   string
	err    error
}

// registerBehind sends sessionID's registration in consumer mode to listener on a goroutine of its
// own, since a barrier holds it, and hands its answer over once it comes.
func registerBehind(t *testing.T, listener *listenertest.Listener, sessionID string) <-chan heldRegistration {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.Port)+"/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1")))
	if err != nil {
		t.Fatalf("build the registration of %s: %v", sessionID, err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	request.Header.Set("Content-Type", "application/json")
	answers := make(chan heldRegistration, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answers <- heldRegistration{err: err}
			return
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		answers <- heldRegistration{status: response.StatusCode, body: string(body), err: err}
	}()
	return answers
}

// requireRegistered waits for the answer registerBehind hands over, and fails the row unless it is
// the registration's 200.
func requireRegistered(t *testing.T, sessionID string, answers <-chan heldRegistration) {
	t.Helper()
	answer := testwait.Receive(t, "the held registration of "+sessionID+" to answer", answers)
	if answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("the held registration of %s answered %d %s (%v), want 200", sessionID, answer.status, answer.body, answer.err)
	}
}

// rebindItself deletes machine's durable, so listener's own self-health monitor loses the binding
// and its rebuild binds it again, with no other process of the machine to hold it meanwhile, and
// waits for the relays to follow the loss and the gain.
func rebindItself(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string) {
	t.Helper()
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the durable of %s: %v", machine, err)
	}
	awaitRelaying(t, listener, []bool{true, false, true})
}

// rollingDeploy is the start of a rolling deploy of machine on uri: P1 holds the binding, and P2,
// of the same machine id, has read P1 holding it and waits to bind. sessionID's entry names
// consumer delivery on elsewhere, as both listeners' caches list it.
func rollingDeploy(t *testing.T, uri, machine, elsewhere, sessionID string) (p1, p2 *listenertest.Listener, publisher *bus.Client) {
	t.Helper()
	p1 = startMoveListener(t, uri, machine, false)
	publisher = connectPublisher(t, uri)
	p2 = startMoveListener(t, uri, machine, true)
	p2.Control.Release(t, initialBindHold(t, p2).ID)
	p2.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, p1, p2)
	return p1, p2, publisher
}

// T1, the review's trace. During a rolling deploy, a session whose entry names another machine
// registers through P2, which does not hold the binding yet, while P1, which holds it, relays the
// session. P2's relay loop is held at listener-before-ownership-drain from the registration's notice
// until P1 has stopped and P2 has bound, so one pass of P2's takes the notice and the gain together.
// P1 stays bound until the control stream reports P2 actually reading it as holder after the
// registration's answer. That read advances P2's epoch past the mark's. P2's later relay start
// counts binding and no machine move, since P1 relayed the session meanwhile.
func TestAGainAfterAnotherProcessRelayedTheSessionCountsABindingMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-rolling", "marks-rolling-elsewhere", "ses_marks_rolling"
	p1, p2, publisher := rollingDeploy(t, uri, machine, elsewhere, sessionID)
	drain := p2.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq, relayed := p2.Control.Seq(t), p1.Control.Seq(t)
	registerMoveSession(t, p2, sessionID)
	p2.Control.AwaitReached(t, seq, drain)
	awaitRelayPull(t, p1, relayed, sessionID)
	p2.Control.Await(t, p2.Control.Seq(t), "P2 to read P1 holding the binding after the registration", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindHolderRead
	})
	stopMoveListener(t, p1, publisher, machine)
	awaitRelaying(t, p2, []bool{true})
	seq = p2.Control.Seq(t)
	p2.Control.Release(t, drain.ID)
	awaitRelayPull(t, p2, seq, sessionID)
	requireProcessMoves(t, p2, 0, 1)
}

// T5, a machine move during a rolling deploy. A session whose entry names another machine
// registers through P2, which does not hold the binding yet, while P1 holds it. P1, which relays
// the session, counts its machine move: its session cache applied P2's write, a change from the
// other machine's entry to this machine's, which marked the session. P1 stays bound until the
// control stream reports P2 reading it as holder after the registration's answer. P2's start of
// the session, once P1 has stopped and P2 has bound, counts binding and no machine move.
func TestTheProcessThatRelaysASessionCountsItsMachineMoveWhicheverProcessServedIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-relayer", "marks-relayer-elsewhere", "ses_marks_relayer"
	p1, p2, publisher := rollingDeploy(t, uri, machine, elsewhere, sessionID)
	relayed := p1.Control.Seq(t)
	registerMoveSession(t, p2, sessionID)
	awaitRelayPull(t, p1, relayed, sessionID)
	requireProcessMoves(t, p1, 1, 0)
	p2.Control.Await(t, p2.Control.Seq(t), "P2 to read P1 holding the binding after the registration", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindHolderRead
	})
	seq := p2.Control.Seq(t)
	stopMoveListener(t, p1, publisher, machine)
	awaitRelayPull(t, p2, seq, sessionID)
	requireProcessMoves(t, p2, 0, 1)
}

// T2, a crossing write. A registration of a session whose entry names another machine sets its
// mark while the listener holds the binding, and registration-after-mark-before-entry-write holds
// its entry write while the listener loses the binding, binds it again and its relay loop applies
// that gain, which finds the session another machine's. Released, the write starts the session's
// relay here, held at listener-before-ownership-drain until the registration has answered, and
// that relay's start counts a machine move.
func TestAnEntryWriteHeldAcrossALossAndAGainCountsAMachineMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-crossing", "marks-crossing-elsewhere", "ses_marks_crossing"
	listener := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	write := listener.Control.Arm(t, barrierRegistrationAfterMarkBeforeEntryWrite, listenertest.Selector{SessionID: sessionID})
	answers := registerBehind(t, listener, sessionID)
	listener.Control.AwaitReached(t, 0, write)
	seq := listener.Control.Seq(t)
	rebindItself(t, listener, publisher, machine)
	gain := listener.Control.Await(t, seq, "the relay loop to start the rebind's gain", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventGainStart
	})
	listener.Control.Await(t, gain.Seq, "the relay loop to finish the gain's pass", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventLoopPass && event.Owned != nil && *event.Owned
	})
	drain := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq = listener.Control.Seq(t)
	listener.Control.Release(t, write.ID)
	requireRegistered(t, sessionID, answers)
	listener.Control.AwaitReached(t, seq, drain)
	listener.Control.Release(t, drain.ID)
	awaitRelayPull(t, listener, seq, sessionID)
	requireProcessMoves(t, listener, 1, 0)
}

// T3, the pre-write pass. registration-after-mark-before-entry-write holds a marked registration's
// entry write on a listener that holds the binding, while a pass of its relay loop reads the
// session's earlier entry, another machine's, which that machine writes again: the pass finds the
// session not this listener's (relayCancelNotOurs). Released, the write starts the session's relay
// here, held at listener-before-ownership-drain until the registration has answered, and that
// relay's start counts a machine move.
func TestAPassThatReadsTheEarlierEntryBeforeTheWriteLeavesTheMachineMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-prewrite", "marks-prewrite-elsewhere", "ses_marks_prewrite"
	listener := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	registrar := moveRegistrar(t, publisher)
	registeredOn(t, registrar, sessionID, elsewhere, listener)
	write := listener.Control.Arm(t, barrierRegistrationAfterMarkBeforeEntryWrite, listenertest.Selector{SessionID: sessionID})
	answers := registerBehind(t, listener, sessionID)
	listener.Control.AwaitReached(t, 0, write)
	// The other machine's write is the only change the cache hears meanwhile, so the loop's wake
	// is its notice, and the pass after the release applies it.
	pass := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	registeredOn(t, registrar, sessionID, elsewhere, listener)
	listener.Control.AwaitReached(t, seq, pass)
	seq = listener.Control.Seq(t)
	listener.Control.Release(t, pass.ID)
	listener.Control.Await(t, seq, "the pass that read the earlier entry to finish", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventLoopPass
	})
	drain := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq = listener.Control.Seq(t)
	listener.Control.Release(t, write.ID)
	requireRegistered(t, sessionID, answers)
	listener.Control.AwaitReached(t, seq, drain)
	listener.Control.Release(t, drain.ID)
	awaitRelayPull(t, listener, seq, sessionID)
	requireProcessMoves(t, listener, 1, 0)
}

// T4, a departed session. A session whose entry names another machine registers through a listener
// that holds the binding, which stamps its mark, while listener-before-ownership-drain holds the
// relay loop, so its relay has not started. The session's clean stop (DELETE /v1/sessions/<id>)
// takes its record out of the listener's cache, which drops the stamped mark. A fresh registration
// of the session, whose previous entry is gone, starts a relay that counts no move.
func TestADepartedSessionsMarkCountsNoMoveForItsNextRegistration(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-departed", "marks-departed-elsewhere", "ses_marks_departed"
	listener := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	drain := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	registerMoveSession(t, listener, sessionID)
	listener.Control.AwaitReached(t, seq, drain)
	if status, body := callListener(t, listener.Port, http.MethodDelete, "/v1/sessions/"+sessionID, ""); status/100 != 2 {
		t.Fatalf("the clean stop of %s answered %d: %s", sessionID, status, body)
	}
	// The stop takes the record out of the listener's cache, and its consumer after its answer: the
	// fresh registration below makes a consumer of its own, which that delete must not take.
	process := &listenerProcess{Process: listener.Process, port: listener.Port}
	testwait.Until(t, "the listener to list "+sessionID+" no more", func() (string, bool) {
		machine := listedMachine(t, process, sessionID)
		return machine, machine == ""
	})
	consumer := fixedConsumerName(t, sessionID)
	testwait.Until(t, sessionID+"'s consumer to go with its clean stop", func() (string, bool) {
		_, err := publisher.JS().ConsumerInfo(bus.Stream, consumer)
		return fmt.Sprint(err), errors.Is(err, natsgo.ErrConsumerNotFound)
	})
	listener.Control.Release(t, drain.ID)
	seq = listener.Control.Seq(t)
	registerMoveSession(t, listener, sessionID)
	awaitRelayPull(t, listener, seq, sessionID)
	requireProcessMoves(t, listener, 0, 0)
}

// F, a rebind of the same process. A session whose entry names another machine registers through a
// listener that holds the binding, which stamps its mark, while listener-before-ownership-drain
// holds the relay loop, so its relay has not started. The listener loses the binding and binds it
// again itself, with no other process holding it between: the rebind read no other holder, so it
// keeps the bind epoch the mark was stamped with. Released, the loop's gain starts the session's
// relay, whose start counts a machine move: the mark still stands for a session no other process of
// the machine relayed.
func TestARebindOfTheSameProcessKeepsAMarkStampedBeforeIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-rebind", "marks-rebind-elsewhere", "ses_marks_rebind"
	listener := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	drain := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	registerMoveSession(t, listener, sessionID)
	listener.Control.AwaitReached(t, seq, drain)
	rebindItself(t, listener, publisher, machine)
	seq = listener.Control.Seq(t)
	listener.Control.Release(t, drain.ID)
	awaitRelayPull(t, listener, seq, sessionID)
	requireProcessMoves(t, listener, 1, 0)
}

// F2, a mark made while the listener does not hold the binding. A listener that held the binding
// loses it, and listener-before-bind holds its rebuild's bind; meanwhile a session whose entry names
// another machine registers through it, which stamps its mark with the bind epoch, which the loss
// left as it was. Released, the rebind reads no other holder and keeps that epoch, and its gain's
// start of the session counts a machine move.
func TestARebindWithNoOtherHolderKeepsAMarkMadeWhileUnbound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-unbound", "marks-unbound-elsewhere", "ses_marks_unbound"
	listener := startMoveListener(t, uri, machine, false)
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	bind := listener.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the durable of %s: %v", machine, err)
	}
	listener.Control.AwaitReached(t, seq, bind)
	awaitRelaying(t, listener, []bool{true, false})
	registerMoveSession(t, listener, sessionID)
	seq = listener.Control.Seq(t)
	listener.Control.Release(t, bind.ID)
	awaitRelaying(t, listener, []bool{true, false, true})
	awaitRelayPull(t, listener, seq, sessionID)
	requireProcessMoves(t, listener, 1, 0)
}
