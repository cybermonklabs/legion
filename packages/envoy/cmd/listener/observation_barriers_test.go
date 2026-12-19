package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readyLine is the line a listener writes once it holds its machine's durable binding.
const readyLine = `"msg":"envoy-listener ready (NATS connected)"`

// Every barrier of the observation build holds what it names until the test releases it, and waits
// on the context its docs name (observation_barriers.go). listenertest names the same barriers.
//
// The listener's own seven run in one listener process of the observation build, which its start
// holds at listener-before-bind (ENVOY_OBSERVATION_HOLD), so /v1 answers a registration while the
// bind waits and the bind goes on at the release. Then, for session s1: relay-before-restart holds
// its first run, while s2's relay delivers a frame; s1's move to another machine cancels the held
// run, whose reach ends canceled, and on its move back the run replacing it is held by the same hold.
// relay-after-restart-before-pull holds that run with the boundary its start read, and
// relay-before-pull holds its first wire-level pull request, which a tap of the consumer's pull
// subject is sent only after the release, as the request's publish event follows the release's. A
// hold armed by session and run id then holds that run's renewal, which the server's expiry of the
// first request (30 s) brings; a new epoch cancels the run, its held renewal is never sent, and the
// next request the server sees is the new run's first, which the old run's hold lets pass. For s2:
// relay-before-move-heard sets aside the record that moves it to another machine while a third
// session's record applies and the listener still lists s2 as its own and relays it, and applies
// the record at the release; armed again, it ends canceled when s2's run ends at its clean stop.
// The process barriers: listener-before-health-check holds the self-health monitor's first probe;
// with the durable deleted meanwhile, the probe's release has the real callers of setOwned set it
// false and, once the rebuild's listener-before-bind is released, true, while
// listener-before-ownership-drain holds the relay loop, whose pass completes only at its release.
// Last, a SIGTERM stops the listener while the loop is held there.
//
// relay-start-after-judgment-before-record's row holds the barrier primitive itself: a hold armed
// by session and acquisition ordinal catches that session's reach of that acquisition and no
// other, its reached event names the bind id of the reach, it waits on the context it is given
// (the listener's stopping one), and a hold armed by bind id selects the same reach directly. Its
// call site, a gain's relay start (sessionRelays.startRecordHold), is held in a listener process
// by TestTheRelayLogRecordsSplitByListenerRelayAndRun. registration-after-mark-before-entry-write,
// armed by session, holds a registration's entry write in a listener process in
// TestAnEntryWriteHeldAcrossALossAndAGainCountsAMachineMove and
// TestAPassThatReadsTheEarlierEntryBeforeTheWriteLeavesTheMachineMove.
func TestEachObservationBarrierHoldsItsSessionUntilReleased(t *testing.T) {
	t.Parallel()
	if !slices.Equal(observationBarrierNames, listenertest.Barriers) {
		t.Fatalf("the listener's barriers are %v and listenertest names %v", observationBarrierNames, listenertest.Barriers)
	}

	t.Run(barrierRelayStartAfterJudgmentBeforeRecord, func(t *testing.T) {
		t.Parallel()
		requireDelayedRecordSelection(t)
	})

	t.Run("the listener process", func(t *testing.T) {
		t.Parallel()
		observedListenerBarriers(t)
	})
}

// awaitObservedEvent is the first of o's events numbered after after that match holds, waiting for
// o to append another while none does.
func awaitObservedEvent(t testing.TB, o *observation, after uint64, what string, match func(observationEvent) bool) observationEvent {
	t.Helper()
	for {
		events, appended := o.eventsAfter(after)
		for _, event := range events {
			if match(event) {
				return event
			}
			after = event.Seq
		}
		testwait.Receive(t, what, appended)
	}
}

// requireDelayedRecordSelection holds relay-start-after-judgment-before-record through the barrier
// primitive the observation build serves (observation).
func requireDelayedRecordSelection(t *testing.T) {
	const barrier = barrierRelayStartAfterJudgmentBeforeRecord
	o := newObservation()
	awaitEvent := func(after uint64, what string, match func(observationEvent) bool) observationEvent {
		t.Helper()
		return awaitObservedEvent(t, o, after, what, match)
	}
	reach := func(stopping context.Context, point observationPoint) <-chan bool {
		held := make(chan bool, 1)
		go func() { held <- o.wait(stopping, barrier, point, nil) }()
		return held
	}

	hold, err := o.arm(barrier, observationPoint{SessionID: "ses_delayed", Acquisition: 2})
	if err != nil {
		t.Fatalf("arm a hold by session and acquisition: %v", err)
	}
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	for _, point := range []observationPoint{
		{SessionID: "ses_other", Acquisition: 2, BindID: "bind-2"},
		{SessionID: "ses_delayed", Acquisition: 1, BindID: "bind-1"},
	} {
		if held := testwait.Receive(t, fmt.Sprintf("the reach %+v to pass", point), reach(stopping, point)); held {
			t.Fatalf("the hold of %+v caught the reach %+v", hold.Selector, point)
		}
	}
	if o.wait(stopping, barrierRelayBeforeRestart, observationPoint{SessionID: "ses_delayed", Acquisition: 2}, nil) {
		t.Fatalf("the hold of %s caught a reach of %s", barrier, barrierRelayBeforeRestart)
	}

	selected := observationPoint{SessionID: "ses_delayed", RunID: "run-old", Acquisition: 2, BindID: "bind-2"}
	held := reach(stopping, selected)
	reached := awaitEvent(0, "the reach of ses_delayed's second acquisition to be held", func(event observationEvent) bool {
		return event.Kind == observationReached && event.Hold == hold.ID
	})
	if reached.BindID != "bind-2" || reached.observationPoint != selected {
		t.Fatalf("the held reach names %+v, want %+v with its bind id", reached.observationPoint, selected)
	}
	if holds := o.list(); len(holds) != 1 || !slices.Equal(holds[0].Reached, []observationPoint{selected}) {
		t.Fatalf("the holds list %+v, want the hold with its one reach", holds)
	}
	select {
	case <-held:
		t.Fatal("the held reach went on before its release")
	default:
	}
	if err := o.release(hold.ID); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	if !testwait.Receive(t, "the held reach to go on at its release", held) {
		t.Fatal("the reach the hold caught reports no hold")
	}
	awaitEvent(reached.Seq, "the reach's release", func(event observationEvent) bool {
		return event.Kind == observationReleased && event.Hold == hold.ID
	})

	byBind, err := o.arm(barrier, observationPoint{BindID: "bind-3"})
	if err != nil {
		t.Fatalf("arm a hold by bind id: %v", err)
	}
	held = reach(stopping, observationPoint{SessionID: "ses_third", Acquisition: 3, BindID: "bind-3"})
	reached = awaitEvent(reached.Seq, "the reach of bind-3 to be held", func(event observationEvent) bool {
		return event.Kind == observationReached && event.Hold == byBind.ID
	})
	stop()
	testwait.Receive(t, "the held reach to go on once its context ended", held)
	awaitEvent(reached.Seq, "the reach to end canceled", func(event observationEvent) bool {
		return event.Kind == observationCanceled && event.Hold == byBind.ID
	})
	o.stop()
	if _, err := o.arm(barrier, observationPoint{}); err == nil {
		t.Fatal("a hold was armed once the listener stopped")
	}
	if holds := o.list(); len(holds) != 0 {
		t.Fatalf("the listener's stop left holds %+v", holds)
	}
}

// observedListenerBarriers drives the listener's own barriers in one process of the observation
// build (TestEachObservationBarrierHoldsItsSessionUntilReleased says how).
func observedListenerBarriers(t *testing.T) {
	uri := testnats.URL(t)
	const machineID, elsewhere = "observed-barriers", "observed-barriers-elsewhere"
	const s1, s2, s3 = "ses_observed_one", "ses_observed_two", "ses_observed_three"
	// The consumer calls of a held restart run within their budget, which the holds must not
	// spend: storeRequestWaitBuild raises it.
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{"main.storeRequestWaitBuild=150s"}})
	started := listenertest.Start(t, listenertest.Options{
		Binary: binary, NATSURL: uri, MachineID: machineID, Token: listenerTestToken,
		Observe: true, Holds: []string{barrierListenerBeforeBind},
	})
	listener := &listenerProcess{Process: started.Process, port: started.Port}
	control := started.Control
	publisher := connectPublisher(t, uri)
	one := listenertest.StartStandIn(t, testnats.Connect(t, uri), s1, listenertest.Done)
	two := listenertest.StartStandIn(t, testnats.Connect(t, uri), s2, listenertest.Done)
	released := func(after uint64, hold listenertest.Hold) listenertest.Event {
		t.Helper()
		return control.Await(t, after, "the release of hold "+hold.ID, func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventReleased && event.Hold == hold.ID
		})
	}

	// listener-before-bind holds the start; /v1 answers meanwhile.
	holds := control.Holds(t)
	if len(holds) != 1 || holds[0].Barrier != barrierListenerBeforeBind {
		t.Fatalf("the listener holds %+v, want the hold of %s its start was given", holds, barrierListenerBeforeBind)
	}
	bindHold := holds[0]
	control.AwaitReached(t, 0, bindHold)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s1, "epoch-1"))
	if lines := started.Output.Lines(readyLine); lines != "" {
		t.Fatalf("the listener is ready while its bind is held: %s", lines)
	}
	restartHold := control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: s1})
	healthHold := control.Arm(t, barrierListenerBeforeHealthCheck, listenertest.Selector{})
	seq := control.Seq(t)
	control.Release(t, bindHold.ID)
	started.WaitForOutput(t, readyLine)
	control.Await(t, seq, "the gain's start", func(event listenertest.Event) bool { return event.Kind == listenertest.EventGainStart })

	// relay-before-restart holds s1's first run, and s2's relay runs meanwhile.
	first := control.AwaitReached(t, seq, restartHold)
	if first.SessionID != s1 || first.RunID == "" {
		t.Fatalf("relay-before-restart held %+v, want a run of %s named by its id", first.Point, s1)
	}
	const heldMarker = "for s1 while its restart is held"
	publish(t, publisher, newEnvelope("agent", contracts.LegacyAgentSubject(s1), heldMarker))
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s2, "epoch-1"))
	requireFrameOf(t, two, publisher, s2, "for s2 while s1's restart is held")
	if frames := one.Frames(); frames != 0 {
		t.Fatalf("s1 received %d frames while its restart was held", frames)
	}

	// The held run's cancellation ends its reach; the run replacing it is held in turn. A new epoch
	// would not cancel it: a run that has not restarted yet takes the registration at its first
	// restart (sessionRelays.apply, relayRun.restartedBefore). So s1 moves to another machine, which
	// cancels its run as no longer this listener's, and back, which starts a new run.
	registrar, err := session.OpenSessionRegistry(t.Context(), publisher.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the test's session registry: %v", err)
	}
	t.Cleanup(registrar.StopWatch)
	register := func(sessionID, machine string) {
		t.Helper()
		if err := registrar.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: machine, Delivery: session.DeliveryConsumer, Epoch: "epoch-1", Projects: []string{}}); err != nil {
			t.Fatalf("register %s through %s: %v", sessionID, machine, err)
		}
	}
	seq = control.Seq(t)
	register(s1, elsewhere)
	control.Await(t, seq, "the cancelled run's reach of relay-before-restart to end", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventCanceled && event.Hold == restartHold.ID && event.RunID == first.RunID
	})
	listener.awaitSessionMachine(t, s1, elsewhere)
	register(s1, machineID)
	second := control.Await(t, seq, "the replacing run's reach of relay-before-restart", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReached && event.Hold == restartHold.ID && event.RunID != first.RunID
	})

	// relay-after-restart-before-pull, then relay-before-pull at the first wire-level request.
	consumer, _ := bus.SessionConsumerName(s1)
	tap := tapPullRequests(t, uri, consumer)
	afterHold := control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: s1})
	pullHold := control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: s1})
	seq = control.Seq(t)
	control.Release(t, restartHold.ID)
	after := control.AwaitReached(t, seq, afterHold)
	// Nothing is stored between the held start's read and this one, so the start reports the
	// stream's last sequence this reads: the message stored for s2 among them.
	stream, err := publisher.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	if after.RunID != second.RunID || after.Boundary == nil || after.Boundary.StreamID == "" || after.Boundary.Kept || after.Boundary.LastSeq == 0 || after.Boundary.LastSeq != stream.State.LastSeq {
		t.Fatalf("relay-after-restart-before-pull held %+v with boundary %+v, want run %s with the start's boundary, recreated, its last sequence the stream's %d", after.Point, after.Boundary, second.RunID, stream.State.LastSeq)
	}
	control.Release(t, afterHold.ID)
	firstPull := control.AwaitReached(t, seq, pullHold)
	if firstPull.RunID != second.RunID || firstPull.Request == nil || firstPull.Request.Ordinal != 1 || firstPull.Request.Kind != "first" {
		t.Fatalf("relay-before-pull held %+v, request %+v; want the first request of run %s", firstPull.Point, firstPull.Request, second.RunID)
	}
	control.Release(t, pullHold.ID)
	sent := control.Await(t, firstPull.Seq, "the first request's publish", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.RunID == second.RunID && event.Request.Ordinal == 1
	})
	if release := released(firstPull.Seq, pullHold); release.Seq > sent.Seq || sent.Request.Error != "" || sent.Request.Inbox != firstPull.Request.Inbox {
		t.Fatalf("the first request was published at event %d (%+v), its hold released at %d; want it published after the release, on the held request's inbox", sent.Seq, sent.Request, release.Seq)
	}
	if msg := tap.next(t, "the first request of run "+second.RunID); msg.Reply != sent.Request.Inbox {
		t.Fatalf("the server was sent a request answered on %s, want the published one's %s", msg.Reply, sent.Request.Inbox)
	}
	if frame := one.Next(t); !strings.Contains(string(frame.Msg.Data), heldMarker) {
		t.Fatalf("after its restart's release s1 received %s, want its held marker %q", frame.Msg.Data, heldMarker)
	}
	renewHold := control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: s1, RunID: second.RunID})

	// relay-before-move-heard sets aside s2's move while everything else goes on.
	moveHold := control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: s2})
	seq = control.Seq(t)
	register(s2, elsewhere)
	heard := control.AwaitReached(t, seq, moveHold)
	register(s3, elsewhere)
	listener.awaitSessionMachine(t, s3, elsewhere)
	if machine := listedMachine(t, listener, s2); machine != machineID {
		t.Fatalf("with its move held the listener lists %s through %q, want its own %s", s2, machine, machineID)
	}
	requireFrameOf(t, two, publisher, s2, "for s2 while its move is held")
	control.Release(t, moveHold.ID)
	listener.awaitSessionMachine(t, s2, elsewhere)
	released(heard.Seq, moveHold)

	// relay-before-move-heard waits on the session's run: its end applies the record it set aside.
	seq = control.Seq(t)
	register(s2, machineID)
	listener.awaitSessionMachine(t, s2, machineID)
	back := control.Await(t, seq, "a pull request of s2's new run", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == s2 && event.RunID != heard.RunID
	})
	moveHold = control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: s2})
	seq = control.Seq(t)
	register(s2, elsewhere)
	if reach := control.AwaitReached(t, seq, moveHold); reach.RunID != back.RunID {
		t.Fatalf("relay-before-move-heard held s2 for run %q, want its live run %s", reach.RunID, back.RunID)
	}
	if status, body := callListener(t, listener.port, http.MethodDelete, "/v1/sessions/"+s2, ""); status/100 != 2 {
		t.Fatalf("the clean stop of %s answered %d: %s", s2, status, body)
	}
	control.Await(t, seq, "s2's held move to end with its run", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventCanceled && event.Hold == moveHold.ID && event.RunID == back.RunID
	})
	control.Release(t, moveHold.ID)

	// A hold by session and run id holds that run's renewal, and never the run replacing it.
	renewal := control.AwaitReached(t, sent.Seq, renewHold)
	if renewal.RunID != second.RunID || renewal.Request == nil || renewal.Request.Ordinal != 2 || renewal.Request.Kind != "renewal" || renewal.Request.Inbox != sent.Request.Inbox {
		t.Fatalf("the renewal hold held %+v, request %+v; want the second request of run %s on %s", renewal.Point, renewal.Request, second.RunID, sent.Request.Inbox)
	}
	seq = control.Seq(t)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s1, "epoch-3"))
	control.Await(t, seq, "the cancelled run's held renewal to end", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventCanceled && event.Hold == renewHold.ID && event.RunID == second.RunID
	})
	third := control.Await(t, seq, "the replacing run's first request", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPullRequest && event.SessionID == s1 && event.RunID != second.RunID && event.Request.Ordinal == 1
	})
	for _, event := range control.Events(t, seq) {
		if event.Seq < third.Seq && event.Kind == listenertest.EventPullRequest && event.RunID == second.RunID {
			t.Fatalf("the cancelled run published %+v", event.Request)
		}
	}
	if msg := tap.next(t, "the request after the cancelled renewal"); msg.Reply != third.Request.Inbox {
		t.Fatalf("after the cancelled renewal the server was sent a request answered on %s, want the replacing run's first on %s", msg.Reply, third.Request.Inbox)
	}
	control.Release(t, renewHold.ID)

	// listener-before-health-check, the rebuild's listener-before-bind and
	// listener-before-ownership-drain, with setOwned's real callers free.
	control.AwaitReached(t, 0, healthHold)
	ctx := testwait.Context(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machineID), natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the listener's durable: %v", err)
	}
	drainHold := control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	rebindHold := control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq = control.Seq(t)
	control.Release(t, healthHold.ID)
	control.AwaitReached(t, seq, drainHold)
	control.AwaitReached(t, seq, rebindHold)
	awaitRelaying(t, started, []bool{true, false})
	control.Release(t, rebindHold.ID)
	awaitRelaying(t, started, []bool{true, false, true})
	if holds := control.Holds(t); !slices.ContainsFunc(holds, func(hold listenertest.Hold) bool { return hold.ID == drainHold.ID && len(hold.Reached) == 1 }) {
		t.Fatalf("setOwned's callers ran and the loop's hold reads %+v, want it still holding the loop", holds)
	}
	seq = control.Seq(t)
	control.Release(t, drainHold.ID)
	pass := control.Await(t, seq, "the held loop's pass", func(event listenertest.Event) bool { return event.Kind == listenertest.EventLoopPass })
	if release := released(seq, drainHold); release.Seq > pass.Seq || pass.Owned == nil || !*pass.Owned {
		t.Fatalf("the loop passed at event %d owning %v, its hold released at %d; want the pass after the release, owning the binding", pass.Seq, pass.Owned, release.Seq)
	}

	// The listener stops while its loop is held.
	drainHold = control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	seq = control.Seq(t)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s1, "epoch-3"))
	control.AwaitReached(t, seq, drainHold)
	started.Signal(t, syscall.SIGTERM)
	started.WaitExit(t, "SIGTERM with the relay loop held")
	output := started.Output.String()
	if !strings.Contains(output, "envoy-listener shutdown complete") {
		t.Fatalf("the listener stopped with its loop held and no ordered shutdown:\n%s", output)
	}
	if strings.Contains(output, listenertest.EventPullRequest) || strings.Contains(output, `"hold":`) {
		t.Fatalf("the listener logged an event of its control stream:\n%s", output)
	}
}

// requireFrameOf publishes a message for sessionID carrying text and waits for its stand-in to
// receive the frame of it.
func requireFrameOf(t *testing.T, standIn *listenertest.StandIn, publisher *bus.Client, sessionID, text string) {
	t.Helper()
	publish(t, publisher, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), text))
	for {
		if frame := standIn.Next(t); strings.Contains(string(frame.Msg.Data), text) {
			return
		}
	}
}

// listedMachine is the machine listener's GET /v1/sessions lists sessionID through.
func listedMachine(t *testing.T, listener *listenerProcess, sessionID string) string {
	t.Helper()
	status, body := callListener(t, listener.port, http.MethodGet, "/v1/sessions", "")
	var listed []struct {
		SessionID string `json:"session_id"`
		MachineID string `json:"machine_id"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil {
		t.Fatalf("GET /v1/sessions answered %d: %s", status, body)
	}
	for _, row := range listed {
		if row.SessionID == sessionID {
			return row.MachineID
		}
	}
	return ""
}

// awaitRelaying waits for the listener's lines that its relays follow the durable binding to say,
// in order, want.
func awaitRelaying(t *testing.T, listener *listenertest.Listener, want []bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener's relays to follow the binding as %v", want), func() ([]bool, bool) {
		var got []bool
		for line := range strings.Lines(listener.Output.Lines(`"msg":"session relays follow the durable binding"`)) {
			var record struct {
				Relaying bool `json:"relaying"`
			}
			if json.Unmarshal([]byte(line), &record) == nil {
				got = append(got, record.Relaying)
			}
		}
		return got, slices.Equal(got, want)
	})
}

// pullTap is a core subscription of the test's own to one consumer's pull requests
// ($JS.API.CONSUMER.MSG.NEXT.<stream>.<consumer>): the server's JetStream API takes each request
// and the tap is handed a copy, in the order the listener's connection published them.
type pullTap struct{ sub *natsgo.Subscription }

func tapPullRequests(t *testing.T, uri, consumer string) *pullTap {
	t.Helper()
	conn := testnats.Connect(t, uri)
	sub, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + consumer)
	if err != nil {
		t.Fatalf("tap the pull requests of %s: %v", consumer, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the tap of %s: %v", consumer, err)
	}
	return &pullTap{sub: sub}
}

func (tap *pullTap) next(t *testing.T, what string) *natsgo.Msg {
	t.Helper()
	msg, err := tap.sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return msg
}

// The ordinary build refuses ENVOY_OBSERVATION_ADDR and ENVOY_OBSERVATION_HOLD at its start, each
// named, before it serves, and a listener started without them serves no /test/ route on its port
// and no control server.
func TestTheNormalListenerHasNoObservationRoute(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, setting := range []string{observationAddrSetting + "=127.0.0.1:0", observationHoldSetting + "=" + barrierListenerBeforeBind} {
		name, _, _ := strings.Cut(setting, "=")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"ENVOY_MACHINE_ID=observation-refused",
				"NATS_URLS=nats://" + testport.Refused(t),
				"ENVOY_API_TOKEN=" + listenerTestToken,
				setting,
			}
			process := refusedStart(t, cmd)
			if output := process.Output.String(); !strings.Contains(output, name+" is a setting of the listener's observation build") {
				t.Fatalf("the ordinary build did not refuse its start naming %s:\n%s", name, output)
			}
		})
	}
	t.Run("no route", func(t *testing.T) {
		t.Parallel()
		started := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: testnats.URL(t), MachineID: "observation-unserved", Token: listenerTestToken})
		started.WaitForOutput(t, readyLine)
		for _, route := range []struct{ method, path string }{
			{http.MethodGet, "/test/holds"}, {http.MethodPost, "/test/holds"}, {http.MethodPost, "/test/holds/h1/release"},
			{http.MethodGet, "/test/events"}, {http.MethodGet, "/test/clock"}, {http.MethodPost, "/test/clock"},
			{http.MethodGet, "/test/census"},
			{http.MethodGet, "/test/metric-clock"}, {http.MethodPost, "/test/metric-clock"},
			{http.MethodPost, "/test/binding-probe"},
			{http.MethodPost, "/test/jsapi"},
			{http.MethodPost, "/test/publications"},
		} {
			if status, body := callListener(t, started.Port, route.method, route.path, "{}"); status != http.StatusNotFound {
				t.Errorf("%s %s on the ordinary build answered %d, want 404: %s", route.method, route.path, status, body)
			}
		}
		if lines := started.Output.Lines(controlListening); lines != "" {
			t.Fatalf("the ordinary build serves a control server: %s", lines)
		}
	})
}

// controlListening is the message of the observation build's line naming its control server's
// address (observation_hooks_control.go), which the ordinary build never writes.
const controlListening = "observation control listening"
