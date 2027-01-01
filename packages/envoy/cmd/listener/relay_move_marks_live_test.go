package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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

func holdRebind(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string) listenertest.Hold {
	t.Helper()
	hold := listener.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	durable := bus.ListenerDurable(machine)
	if err := publisher.JS().DeleteConsumer(bus.Stream, durable, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the durable of %s: %v", machine, err)
	}
	listener.Control.AwaitReached(t, seq, hold)
	if _, err := publisher.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t))); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("read %s's durable while the rebind is held: %v, want consumer not found", machine, err)
	}
	return hold
}

func finishRebind(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, hold listenertest.Hold, first map[string]any) {
	t.Helper()
	from := serverNow(t, publisher)
	listener.Control.Release(t, hold.ID)
	second := awaitLogRecords(t, listener, relayEventBind, nil, 2)[1]
	requireLiveBindRecord(t, second, bindBranchSame, nil, time.Time{}, time.Time{}, from, serverNow(t, publisher), bindReadStreamInfo)
	if second["bind_id"] == first["bind_id"] || second["process_id"] != first["process_id"] {
		t.Errorf("rebind %v must have a new bind ID in the same process as %v", second, first)
	}
	listener.WaitForOutput(t, `"msg":"durable resubscribed"`)
}

func rebindItself(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string, first map[string]any) {
	t.Helper()
	finishRebind(t, listener, publisher, holdRebind(t, listener, publisher, machine), first)
}

func requireNoNewRelayGain(t *testing.T, listener *listenertest.Listener, after uint64) {
	t.Helper()
	awaitRelaying(t, listener, []bool{true})
	for _, event := range listener.Control.Events(t, after) {
		if event.Kind == listenertest.EventGainStart || event.Kind == listenertest.EventStopAll {
			t.Fatalf("an in-term rebind changed relay ownership: %+v", event)
		}
	}
}

func rollingDeploy(t *testing.T, uri, machine, elsewhere, sessionID string) (p1, p2 *listenertest.Listener, publisher *bus.Client) {
	t.Helper()
	p1 = startMoveListener(t, uri, machine, false)
	publisher = connectPublisher(t, uri)
	p2 = launchMoveListener(t, uri, machine, true)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, p1, p2)
	return p1, p2, publisher
}

// The standby's registration notice and receive-term gain reach its loop in the same pass.
// Its first durable read sees a real push binding without a lease, making the standby's
// machine-move mark stale before it starts the relay.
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
	requireStandbyBeforeBind(t, p2)
	finishRollingBind(t, p1, p2, publisher, machine)
	seq = p2.Control.Seq(t)
	p2.Control.Release(t, drain.ID)
	awaitRelayPull(t, p2, seq, sessionID)
	requireProcessMoves(t, p2, 0, 1)
}

func finishRollingBind(t *testing.T, active, standby *listenertest.Listener, publisher *bus.Client, machine string) {
	t.Helper()
	stopMoveListener(t, active, publisher, machine)
	hold := initialBindHold(t, standby)
	standby.Control.AwaitReached(t, 0, hold)
	binding, _ := bindWithoutReceiveLease(t, publisher, machine)
	releaseBindAfterHolderRead(t, standby, hold, binding, 1)
	awaitRelaying(t, standby, []bool{true})
}

// The lease holder counts the machine move from a write served by the standby. When that
// standby takes the lease and reads a push binding, it counts binding, not machine.
func TestTheProcessThatRelaysASessionCountsItsMachineMoveWhicheverProcessServedIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-relayer", "marks-relayer-elsewhere", "ses_marks_relayer"
	p1, p2, publisher := rollingDeploy(t, uri, machine, elsewhere, sessionID)
	relayed := p1.Control.Seq(t)
	registerMoveSession(t, p2, sessionID)
	awaitRelayPull(t, p1, relayed, sessionID)
	requireProcessMoves(t, p1, 1, 0)
	requireStandbyBeforeBind(t, p2)
	seq := p2.Control.Seq(t)
	finishRollingBind(t, p1, p2, publisher, machine)
	awaitRelayPull(t, p2, seq, sessionID)
	requireProcessMoves(t, p2, 0, 1)
}

// The entry write straddles a real receive-term loss and gain. The gain pass still sees the
// earlier entry on the other machine; when the marked write is released it counts a machine move.
func TestAnEntryWriteHeldAcrossALossAndAGainCountsAMachineMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-crossing", "marks-crossing-elsewhere", "ses_marks_crossing"
	proxy := startListenerRelay(t, uri)
	const instance = "marks-crossing-pod"
	listener := startMoveListener(t, proxy.relayed, machine, false, "ENVOY_INSTANCE_ID="+instance)
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	write := listener.Control.Arm(t, barrierRegistrationAfterMarkBeforeEntryWrite, listenertest.Selector{SessionID: sessionID})
	answers := registerBehind(t, listener, sessionID)
	listener.Control.AwaitReached(t, 0, write)
	seq := listener.Control.Seq(t)
	heal := cutMoveLease(t, proxy, instance)
	awaitMoveTermLoss(t, listener, seq)
	seq = listener.Control.Seq(t)
	heal()
	gain := listener.Control.Await(t, seq, "the relay loop to start a new receive term", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventGainStart
	})
	listener.Control.Await(t, gain.Seq, "the relay loop to finish the gain's pass", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventLoopPass && event.Owned != nil && *event.Owned
	})
	awaitRelaying(t, listener, []bool{true, false, true})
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

// A registration stamps its mark before an in-term durable rebuild. The mark still counts once
// the relay loop resumes because the rebuild does not hand ownership to another process.
func TestARebindOfTheSameProcessKeepsAMarkStampedBeforeIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-rebind", "marks-rebind-elsewhere", "ses_marks_rebind"
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false, relayLogOn)
	first := awaitLogRecords(t, listener, relayEventBind, nil, 1)[0]
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	drain := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq := listener.Control.Seq(t)
	registerMoveSession(t, listener, sessionID)
	listener.Control.AwaitReached(t, seq, drain)
	rebindItself(t, listener, publisher, machine, first)
	listener.Control.Release(t, drain.ID)
	awaitRelayPull(t, listener, seq, sessionID)
	requireNoNewRelayGain(t, listener, seq)
	requireProcessMoves(t, listener, 1, 0)
}

// The listener records the move while there is no durable. Its receive term and mark survive the
// rebuild, so the ensuing registration start counts a machine move without a new gain.
func TestARebindWithNoOtherHolderKeepsAMarkMadeWhileUnbound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, sessionID = "marks-unbound", "marks-unbound-elsewhere", "ses_marks_unbound"
	listener := startMoveListenerOf(t, fastHealthMoveListenerBinary(t), uri, machine, false, relayLogOn)
	first := awaitLogRecords(t, listener, relayEventBind, nil, 1)[0]
	publisher := connectPublisher(t, uri)
	registeredOn(t, moveRegistrar(t, publisher), sessionID, elsewhere, listener)
	seq := listener.Control.Seq(t)
	bind := holdRebind(t, listener, publisher, machine)
	drain := listener.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	registerMoveSession(t, listener, sessionID)
	listener.Control.AwaitReached(t, seq, drain)
	finishRebind(t, listener, publisher, bind, first)
	listener.Control.Release(t, drain.ID)
	awaitRelayPull(t, listener, seq, sessionID)
	requireNoNewRelayGain(t, listener, seq)
	requireProcessMoves(t, listener, 1, 0)
}
