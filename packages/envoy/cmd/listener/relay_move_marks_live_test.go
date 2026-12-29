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

func registeredOn(t *testing.T, registrar *session.SessionRegistry, sessionID, machine string, listeners ...*listenertest.Listener) {
	t.Helper()
	if err := registrar.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: machine, Delivery: session.DeliveryConsumer, Epoch: "epoch-0", Projects: []string{}}); err != nil {
		t.Fatalf("register %s through %s: %v", sessionID, machine, err)
	}
	for _, listener := range listeners {
		(&listenerProcess{Process: listener.Process, port: listener.Port}).awaitSessionMachine(t, sessionID, machine)
	}
}

func moveRegistrar(t *testing.T, publisher *bus.Client) *session.SessionRegistry {
	t.Helper()
	registrar, err := session.OpenSessionRegistry(t.Context(), publisher.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the test's session registry: %v", err)
	}
	t.Cleanup(registrar.StopWatch)
	return registrar
}

func awaitRelayPull(t *testing.T, listener *listenertest.Listener, after uint64, sessionID string) listenertest.Event {
	t.Helper()
	return listener.Control.Await(t, after, sessionID+"'s relay to start and pull", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == sessionID
	})
}

type barrierRegistration struct {
	status int
	body   string
	err    error
}

func registerBehind(t *testing.T, listener *listenertest.Listener, sessionID string) <-chan barrierRegistration {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.Port)+"/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1")))
	if err != nil {
		t.Fatalf("build the registration of %s: %v", sessionID, err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	request.Header.Set("Content-Type", "application/json")
	answers := make(chan barrierRegistration, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answers <- barrierRegistration{err: err}
			return
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		answers <- barrierRegistration{status: response.StatusCode, body: string(body), err: err}
	}()
	return answers
}

func requireRegistered(t *testing.T, sessionID string, answers <-chan barrierRegistration) {
	t.Helper()
	answer := testwait.Receive(t, "the held registration of "+sessionID+" to answer", answers)
	if answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("the held registration of %s answered %d %s (%v), want 200", sessionID, answer.status, answer.body, answer.err)
	}
}

func rebindItself(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string) {
	t.Helper()
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the durable of %s: %v", machine, err)
	}
	awaitRelaying(t, listener, []bool{true, false, true})
}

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

func TestAnEntryWriteHeldAcrossALossAndAGainCountsAMachineMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-crossing", "marks-crossing-elsewhere", "ses_marks_crossing"
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false)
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

func TestARebindOfTheSameProcessKeepsAMarkStampedBeforeIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-rebind", "marks-rebind-elsewhere", "ses_marks_rebind"
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false)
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

func TestARebindWithNoOtherHolderKeepsAMarkMadeWhileUnbound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-unbound", "marks-unbound-elsewhere", "ses_marks_unbound"
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false)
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
