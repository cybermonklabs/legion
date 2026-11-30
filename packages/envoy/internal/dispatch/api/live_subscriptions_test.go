package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeLiveKind stands in for the events and agent views, which a live socket starts as it starts
// any kind beside the delivery views. Each subscription it starts sends frames events of its own
// (LiveEventFrame, numbered from 1, each carrying pad bytes), or sends until stopped when frames
// is negative, and then holds until stopped. It hands every subscription it starts to the test.
type fakeLiveKind struct {
	frames  int
	pad     int
	started chan *fakeLiveSubscription
}

func newFakeLiveKind(frames, pad int) *fakeLiveKind {
	return &fakeLiveKind{frames: frames, pad: pad, started: make(chan *fakeLiveSubscription, 256)}
}

// kind is the liveKind a test server holds; resumes is whether it takes an EventsLiveResume.
func (k *fakeLiveKind) kind(resumes bool) liveKind {
	return liveKind{resumes: resumes, start: k.start}
}

func (k *fakeLiveKind) start(ctx context.Context, stream liveStreamer, sub string, view LiveView, resume *EventsLiveResume) (liveSubscription, *LiveError) {
	ctx, cancel := context.WithCancel(ctx)
	running := &fakeLiveSubscription{sub: sub, view: view, resume: resume, holdsPerson: stream.Holds(model.ScopePerson), cancel: cancel, done: make(chan struct{})}
	event := json.RawMessage(`{"pad":"` + strings.Repeat("x", k.pad) + `"}`)
	go func() {
		defer close(running.done)
		for n := 1; k.frames < 0 || n <= k.frames; n++ {
			if err := stream.SendWait(ctx, LiveEventFrame{Type: "event", Sub: sub, ID: strconv.Itoa(n), Event: event}); err != nil {
				running.err = err
				return
			}
			running.sent.Add(1)
		}
		<-ctx.Done()
	}()
	k.started <- running
	return running, nil
}

// next is the next subscription the kind starts. Its one bound is the test binary's deadline
// (testwait.Receive).
func (k *fakeLiveKind) next(t *testing.T, what string) *fakeLiveSubscription {
	t.Helper()
	return testwait.Receive(t, "a subscription started: "+what, k.started)
}

// none fails when the kind starts a subscription within within.
func (k *fakeLiveKind) none(t *testing.T, within time.Duration, what string) {
	t.Helper()
	select {
	case running := <-k.started:
		t.Fatalf("%s: started %q", what, running.sub)
	case <-time.After(within):
	}
}

// fakeLiveSubscription is one subscription a fakeLiveKind started.
type fakeLiveSubscription struct {
	sub         string
	view        LiveView
	resume      *EventsLiveResume
	holdsPerson bool
	cancel      context.CancelFunc
	// done closes once the subscription's goroutine returns; err is then what SendWait answered
	// that ended its sending, nil when it sent every frame.
	done  chan struct{}
	err   error
	sent  atomic.Int64
	stops atomic.Int32
}

func (f *fakeLiveSubscription) stop() {
	f.stops.Add(1)
	f.cancel()
	<-f.done
}

// ended waits for the subscription's goroutine to return, and answers what SendWait answered that
// ended its sending. Its one bound is the test binary's deadline (testwait.Receive).
func (f *fakeLiveSubscription) ended(t *testing.T) error {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("subscription %q to stop running", f.sub), f.done)
	return f.err
}

// liveSubscribe is a page's subscribe frame for view, with resume as its raw JSON when not empty.
func liveSubscribe(sub string, view LiveView, resume string) LiveSubscribe {
	frame := LiveSubscribe{Type: "subscribe", Sub: sub, View: view}
	if resume != "" {
		frame.Resume = json.RawMessage(resume)
	}
	return frame
}

func eventsView() LiveView { return LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveEventsView}} }

func agentView(session string) LiveView {
	return LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveAgentView}, SessionID: &session}
}

// hubSubs is how many subscriptions the hub holds, of every socket.
func hubSubs(hub *deliveryHub) int {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	held := 0
	if hub.generation == nil {
		return 0
	}
	for _, subs := range hub.generation.conns {
		held += len(subs)
	}
	return held
}

func TestASubscriptionPastTheCapIsRefused(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, nil)
	client := rig.dial(t, asUser("alice"))

	// The cap counts every kind: four delivery views, which the hub holds once it has told each
	// delivery is not configured, and events subscriptions for the rest.
	const deliveryViews = 4
	var delivery []string
	for n := range deliveryViews {
		sub := "d" + strconv.Itoa(n)
		delivery = append(delivery, sub)
		client.send(t, deliverySubscribe(sub, livePipelineView(nil)))
	}
	running := map[string]*fakeLiveSubscription{}
	for n := range contracts.LiveSocketMaxSubscriptions - deliveryViews {
		client.send(t, liveSubscribe("e"+strconv.Itoa(n), eventsView(), ""))
		started := events.next(t, "events subscription "+strconv.Itoa(n))
		running[started.sub] = started
	}
	client.refusals(t, "DELIVERY_NOT_CONFIGURED", delivery...)

	// One more, of either kind, is refused, and starts nothing.
	client.send(t, deliverySubscribe("over-d", livePipelineView(nil)))
	client.refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
	client.send(t, liveSubscribe("over-e", eventsView(), ""))
	client.refusal(t, "over-e", "TOO_MANY_SUBSCRIPTIONS")
	events.none(t, 200*time.Millisecond, "a subscribe past the cap")
	if held := hubSubs(rig.served.deliveryHub); held != deliveryViews {
		t.Fatalf("the hub holds %d subscriptions, want the %d under the cap", held, deliveryViews)
	}

	// A sub the socket holds is replaced at the cap, not refused.
	client.send(t, liveSubscribe("e0", eventsView(), ""))
	events.next(t, "e0's replacement")
	if err := running["e0"].ended(t); !errors.Is(err, context.Canceled) && err != nil {
		t.Fatalf("the replaced e0 ended with %v", err)
	}

	// An unsubscribe makes room for one more, and only one.
	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "e1"})
	running["e1"].ended(t)
	client.send(t, liveSubscribe("over-e", eventsView(), ""))
	events.next(t, "over-e, once e1 left")
	client.send(t, deliverySubscribe("over-d", livePipelineView(nil)))
	client.refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
}

// A delivery view the hub ends on its own, as its socket's caller comes to see otherwise
// (refreshSight, deliveryHub.End), ends behind and holds no place under the cap from then on: at
// the cap, a page that has read the ends is answered as many views again under new subs, and one
// more is still refused.
func TestADeliveryViewTheHubEndedHoldsNoPlaceUnderTheCap(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, nil)
	createTestProject(t, rig.handler, "PRIV")
	client := rig.dial(t, asUser("alice"))

	// Events subscriptions, which no change of sight ends here, hold all but a few places of the
	// cap, and delivery views the rest: no more than the hub's frames the socket queues
	// (liveSocketQueue), since the hub sends every view's end at once.
	const deliveryViews = 8
	for n := range contracts.LiveSocketMaxSubscriptions - deliveryViews {
		client.send(t, liveSubscribe("e"+strconv.Itoa(n), eventsView(), ""))
		events.next(t, "events subscription "+strconv.Itoa(n))
	}
	subscribe := func(prefix string) []string {
		subs := make([]string, deliveryViews)
		for n := range subs {
			subs[n] = prefix + strconv.Itoa(n)
			client.send(t, deliverySubscribe(subs[n], livePipelineView(nil)))
		}
		client.refusals(t, "DELIVERY_NOT_CONFIGURED", subs...)
		return subs
	}
	held := subscribe("d")

	// A project made private moves what alice sees, and the hub ends every view she holds.
	seedExec(t, rig.database, "a project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = $1
	`, "PRIV")
	rig.served.accessChanged()
	waiting := map[string]bool{}
	for _, sub := range held {
		waiting[sub] = true
	}
	for len(waiting) > 0 {
		frame := client.next(t, "the end of each of alice's delivery views")
		ended, ok := frame.(LiveEnded)
		if !ok || !waiting[ended.Sub] || ended.Reason != liveEndedBehind {
			t.Fatalf("frame = %+v, want the end (%s) of one of %v not yet ended", frame, liveEndedBehind, held)
		}
		delete(waiting, ended.Sub)
	}

	// None of the ended views holds a place: the cap counts only the views subscribed since.
	subscribe("n")
	client.send(t, deliverySubscribe("over", livePipelineView(nil)))
	client.refusal(t, "over", "TOO_MANY_SUBSCRIPTIONS")
	if subs := hubSubs(rig.served.deliveryHub); subs != deliveryViews {
		t.Fatalf("the hub holds %d subscriptions, want the %d subscribed since the ends", subs, deliveryViews)
	}
}

func TestARepeatedSubReplacesAnotherKind(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(-1, 512)
	held := &heldWrites{}
	// The page reads nothing until the writer is let go, so it answers no ping until then: a
	// heartbeat past the run keeps the pong deadline from ending the socket however long that takes.
	rig := newLiveSocketRig(t, testServerOptions{streamHeartbeat: pastTheRun, liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, held.listen)
	client := rig.open(t, gws.DefaultDialer, asUser("alice"))

	// The writer is held inside its first write of x's events, as a page that reads nothing holds
	// it, while x's events subscription fills the stream queue.
	held.hold(t)
	client.send(t, liveSubscribe("x", eventsView(), ""))
	first := events.next(t, "x's events subscription")
	socket := rig.sockets(t, 1)[0]
	held.waitHeld(t, socket)

	// A delivery view in its place stops it, and the hub's answer waits behind the held writer with
	// x's last frames still on the stream queue. None of them follows the answer.
	client.send(t, deliverySubscribe("x", livePipelineView(nil)))
	if err := first.ended(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("the replaced events subscription's SendWait answered %v, want its context's end", err)
	}
	waitUntil(t, "the hub answers x", func() bool { return len(socket.queue) == 1 })
	if len(socket.stream) == 0 {
		t.Fatal("no frame of x's was left on the stream queue for the answer to overtake")
	}
	held.release()
	client.read()
	for {
		frame := decodeSocketFrame(t, client.take(t, "the hub's answer for x"))
		if refusal, ok := frame.(LiveError); ok {
			if refusal.Sub != "x" || refusal.Code != "DELIVERY_NOT_CONFIGURED" {
				t.Fatalf("refusal = %+v, want DELIVERY_NOT_CONFIGURED for x", refusal)
			}
			break
		}
	}
	client.quiet(t, 500*time.Millisecond, "after the delivery view took x's place")
	if held := hubSubs(rig.served.deliveryHub); held != 1 {
		t.Fatalf("the hub holds %d subscriptions, want x's", held)
	}

	// An events subscription in a delivery view's place leaves the hub.
	client.send(t, liveSubscribe("x", eventsView(), ""))
	second := events.next(t, "x's second events subscription")
	client.event(t, "x")
	if held := hubSubs(rig.served.deliveryHub); held != 0 {
		t.Fatalf("the hub holds %d subscriptions once an events subscription took x's place, want none", held)
	}

	// And an events subscription in another's place stops it.
	client.send(t, liveSubscribe("x", eventsView(), ""))
	events.next(t, "x's third events subscription")
	if err := second.ended(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("the replaced events subscription's SendWait answered %v, want its context's end", err)
	}
	if stops := second.stops.Load(); stops != 1 {
		t.Fatalf("the replaced events subscription was stopped %d times, want once", stops)
	}
}

// The hub's answer to a delivery view goes out before the first frame of an events subscription
// that takes the view's sub, however the writer's pick falls. The hub queued the answer before the
// replacement began. Each round holds the writer between a look at the hub's queue that finds
// nothing waiting and its pick of the next frame, until the answer is on the hub's queue and the
// replacing subscription's first event is on the stream. Both are then ready at once, and Go's
// select picks among ready cases at random, so a writer that trusts its earlier look writes the
// event first in about half of the rounds and passes all of them one time in 2^rounds.
func TestAReplacedDeliveryViewsAnswerGoesOutBeforeItsReplacementsFrames(t *testing.T) {
	t.Parallel()
	const rounds = 40
	events := newFakeLiveKind(1, 0)
	rig := newLiveSocketRig(t, testServerOptions{
		liveKinds: map[string]liveKind{liveEventsView: events.kind(true)},
		// No heartbeat takes one of the writer's turns while the test holds it.
		streamHeartbeat: time.Hour,
	}, nil)
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	writer.holdNext()
	client := rig.dial(t, asUser("alice"))
	socket := rig.sockets(t, 1)[0]
	writer.waitHeld(t)

	for round := range rounds {
		sub := "x" + strconv.Itoa(round)
		// The writer is held after a look that found nothing waiting. The hub answers a delivery
		// view under sub (delivery is not configured), and then an events subscription takes sub
		// and queues its first event.
		client.send(t, deliverySubscribe(sub, livePipelineView(nil)))
		waitUntil(t, "the hub answers "+sub, func() bool { return len(socket.queue) == 1 })
		client.send(t, liveSubscribe(sub, eventsView(), ""))
		running := events.next(t, sub+"'s events subscription")
		waitUntil(t, sub+"'s first event on the stream", func() bool { return len(socket.stream) == 1 })
		if queued := len(socket.queue); queued != 1 {
			t.Fatalf("round %d: the hub's queue holds %d frames when the writer picks, want its answer to %s", round, queued, sub)
		}

		// The writer picks with both ready, writes both, and is held at its next look that finds
		// nothing waiting.
		writer.holdNext()
		writer.release()
		writer.waitHeld(t)
		first := client.next(t, "the first frame for "+sub)
		if event, ok := first.(LiveEventFrame); ok {
			t.Fatalf("round %d: the first event of the events subscription that took %s (%+v) went out before the hub's answer to the delivery view it replaced", round, sub, event)
		}
		if refusal, ok := first.(LiveError); !ok || refusal.Sub != sub || refusal.Code != "DELIVERY_NOT_CONFIGURED" {
			t.Fatalf("round %d: the first frame for %s = %+v, want DELIVERY_NOT_CONFIGURED", round, sub, first)
		}
		client.event(t, sub)
		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: sub})
		running.ended(t)
	}
	// A writer that holds back a stream frame its pick took while the hub's answer waited looks
	// once with that answer waiting and the stream empty. None in every round would mean the pick
	// never took the event first, so no round tested the order.
	if took := writer.streamFirst.Load(); took == 0 {
		t.Fatalf("in none of %d rounds did the writer's pick take the replacement's event ahead of the hub's answer", rounds)
	} else {
		t.Logf("the writer's pick took the replacement's event ahead of the hub's answer in %d of %d rounds", took, rounds)
	}
}

// idleWriterHold holds a live socket's writer at its beforePick, between its look at the hub's
// queue and its pick of the next frame, on a turn whose look found nothing waiting: the hub's
// queue and the stream empty, and no frame the writer took out of the stream waiting to be
// written. holdNext arms one hold, waitHeld waits until the writer is held, and release lets it
// pick.
type idleWriterHold struct {
	armed  atomic.Bool
	held   chan struct{}
	resume chan struct{}
	// done ends every hold when the test ends, ahead of the rig's cleanups, which wait for the
	// socket's writer.
	done chan struct{}
	// streamFirst counts the looks that found a frame on the hub's queue and none on the stream
	// while the stream was shut: a writer holding a stream frame its pick took first.
	streamFirst atomic.Int32
}

func newIdleWriterHold(t *testing.T) *idleWriterHold {
	writer := &idleWriterHold{held: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(func() { close(writer.done) })
	return writer
}

// beforePick is the socket's. takesStream false is a look that found a frame of the hub's queue
// waiting, or one taken out of the stream; the stream's own length says whether one waits there.
func (writer *idleWriterHold) beforePick(socket *liveSocket, takesStream bool) {
	if !takesStream && len(socket.stream) == 0 && len(socket.queue) > 0 {
		writer.streamFirst.Add(1)
	}
	if !takesStream || len(socket.stream) > 0 || !writer.armed.CompareAndSwap(true, false) {
		return
	}
	select {
	case writer.held <- struct{}{}:
	case <-writer.done:
		return
	}
	select {
	case <-writer.resume:
	case <-writer.done:
	}
}

func (writer *idleWriterHold) holdNext() { writer.armed.Store(true) }

// waitHeld waits until the writer is held at a look that found nothing waiting. Its one bound is
// the test binary's deadline (testwait.Receive).
func (writer *idleWriterHold) waitHeld(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the writer held at a look that found nothing waiting", writer.held)
}

func (writer *idleWriterHold) release() { writer.resume <- struct{}{} }

func TestAResumeOfTheWrongShapeIsAnInvalidFrame(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	agent := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{
		liveEventsView: events.kind(true),
		liveAgentView:  agent.kind(false),
	}}, nil)
	client := rig.dial(t, asUser("alice"))
	const session = "6f1c5b1e-8a3c-4b7e-9a51-0d2f3c4b5a69"
	deliveryResume := `{"seq":"0","revs":{"items":{},"maps":{},"counts":{},"fields":{}}}`
	eventsResume := `{"since":"7"}`
	pipeline := LiveView{DeliveryLiveView: livePipelineView(nil)}

	for _, test := range []struct {
		name  string
		frame LiveSubscribe
	}{
		{"an events resume on a delivery view", liveSubscribe("a", pipeline, eventsResume)},
		{"a delivery resume on an events view", liveSubscribe("b", eventsView(), deliveryResume)},
		{"an events resume on an agent view", liveSubscribe("c", agentView(session), eventsResume)},
		{"a delivery resume on an agent view", liveSubscribe("d", agentView(session), deliveryResume)},
		{"a resume that is not an object", liveSubscribe("e", eventsView(), `"7"`)},
	} {
		client.send(t, test.frame)
		client.refusal(t, test.frame.Sub, "INVALID_FRAME")
	}
	events.none(t, 200*time.Millisecond, "an events view with a resume of another shape")
	agent.none(t, 0, "an agent view with a resume")
	if held := hubSubs(rig.served.deliveryHub); held != 0 {
		t.Fatalf("the hub holds %d subscriptions after a delivery view with an events resume", held)
	}

	// Each kind takes its own: an events view its since, an agent view none (null is none), and a
	// delivery view its seq and revisions.
	client.send(t, liveSubscribe("f", eventsView(), eventsResume))
	if started := events.next(t, "an events view with its resume"); started.resume == nil || started.resume.Since != "7" {
		t.Fatalf("the events subscription started with resume %+v, want since 7", started.resume)
	}
	client.send(t, liveSubscribe("g", agentView(session), ""))
	if started := agent.next(t, "an agent view"); started.resume != nil || started.view.SessionID == nil || *started.view.SessionID != session {
		t.Fatalf("the agent subscription started with resume %+v and view %+v", started.resume, started.view)
	}
	client.sendText(t, []byte(`{"type":"subscribe","sub":"h","view":{"kind":"agent","session_id":"`+session+`"},"resume":null}`))
	agent.next(t, "an agent view with a null resume")
	client.send(t, liveSubscribe("i", pipeline, deliveryResume))
	client.refusal(t, "i", "DELIVERY_NOT_CONFIGURED")
}

func TestASubscriptionKnowsWhichScopesItsCallerHolds(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, nil)
	for name, test := range map[string]struct {
		header      http.Header
		holdsPerson bool
	}{
		"a person signed in":      {asUser("alice"), true},
		"the deployment's bearer": {withBearer("agent-token"), false},
	} {
		client := rig.dial(t, test.header)
		client.send(t, liveSubscribe("e", eventsView(), ""))
		if started := events.next(t, name+"'s events subscription"); started.holdsPerson != test.holdsPerson {
			t.Errorf("%s: the subscription's stream says Holds(person) = %t, want %t", name, started.holdsPerson, test.holdsPerson)
		}
	}
}

// A page that reads nothing holds back an events subscription, which waits for room in the stream
// queue rather than dropping frames or closing the socket; once the page reads again it is sent
// every frame, in order.
func TestASlowStreamWaitsAndNeverClosesTheSocket(t *testing.T) {
	t.Parallel()
	const frames = 400
	events := newFakeLiveKind(frames, 512)
	// The page answers no ping while it reads nothing: a heartbeat past the run keeps the pong
	// deadline from ending the socket however long the steps before its read take.
	rig := newLiveSocketRig(t, testServerOptions{streamHeartbeat: pastTheRun, liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}},
		func(listener net.Listener) net.Listener { return smallSendBuffers{listener} })
	client := rig.open(t, smallReadDialer(), asUser("alice"))
	client.send(t, liveSubscribe("slow", eventsView(), ""))
	running := events.next(t, "the slow events subscription")
	socket := rig.sockets(t, 1)[0]
	waitUntil(t, "the stream queue fills while the page reads nothing", func() bool { return streamFull(socket) })

	time.Sleep(300 * time.Millisecond)
	if sent := running.sent.Load(); sent >= frames {
		t.Fatalf("the subscription queued all %d frames while the page read nothing: it never waited", sent)
	}
	if socket.overflowed() {
		t.Fatal("a full stream queue overflowed the socket")
	}

	client.read()
	for n := 1; n <= frames; n++ {
		if event := client.event(t, "slow"); event.ID != strconv.Itoa(n) {
			t.Fatalf("event %s arrived where %d was due", event.ID, n)
		}
	}
	if !client.open() {
		t.Fatalf("the socket ended: %v", client.err)
	}
	if sent := running.sent.Load(); sent != frames {
		t.Fatalf("the subscription sent %d frames, want %d", sent, frames)
	}
}

func TestSendWaitReturnsWhenItsSubscriptionStops(t *testing.T) {
	t.Parallel()
	t.Run("the page unsubscribes", func(t *testing.T) {
		events := newFakeLiveKind(-1, 512)
		held := &heldWrites{}
		// The page never reads, so it answers no ping: a heartbeat past the run keeps the pong
		// deadline from ending the socket however long the steps take.
		rig := newLiveSocketRig(t, testServerOptions{streamHeartbeat: pastTheRun, liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, held.listen)
		client := rig.open(t, gws.DefaultDialer, asUser("alice"))
		held.hold(t)
		client.send(t, liveSubscribe("x", eventsView(), ""))
		running := events.next(t, "x's events subscription")
		socket := rig.sockets(t, 1)[0]
		held.waitHeld(t, socket)

		// The queue never drains, and the page's unsubscribe still ends the wait.
		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "x"})
		if err := running.ended(t); !errors.Is(err, context.Canceled) {
			t.Fatalf("SendWait answered %v once x was unsubscribed, want its context's end", err)
		}
	})

	t.Run("its context ends", func(t *testing.T) {
		stream := &liveSubscriptionStream{socket: &liveSocket{stream: make(chan liveStreamFrame, 1), closed: make(chan struct{})}}
		requireSendWaitWaits(t, stream, context.Background())
		ctx, cancel := context.WithCancel(context.Background())
		returned := sendWaitInBackground(stream, ctx)
		requireNoReturn(t, returned)
		cancel()
		if err := awaitReturn(t, returned); !errors.Is(err, context.Canceled) {
			t.Fatalf("SendWait answered %v once its context ended, want context.Canceled", err)
		}
	})

	t.Run("the socket ends", func(t *testing.T) {
		// The socket's end ends the subscription's context too, which derives from the socket's, and
		// SendWait answers the socket's end whichever of the two it sees first.
		socket := newLiveSocket(context.Background(), nil, nil, nil)
		socket.stream = make(chan liveStreamFrame, 1)
		stream := &liveSubscriptionStream{socket: socket}
		ctx, cancel := context.WithCancel(socket.ctx)
		defer cancel()
		requireSendWaitWaits(t, stream, ctx)
		returned := sendWaitInBackground(stream, ctx)
		requireNoReturn(t, returned)
		socket.ended()
		if err := awaitReturn(t, returned); !errors.Is(err, errLiveSocketClosed) {
			t.Fatalf("SendWait answered %v once the socket ended, want errLiveSocketClosed", err)
		}
		if ctx.Err() == nil {
			t.Fatal("the socket ended and the subscription's context did not")
		}
		if err := stream.SendWait(ctx, "after the end"); !errors.Is(err, errLiveSocketClosed) {
			t.Fatalf("SendWait after the socket ended answered %v, want errLiveSocketClosed", err)
		}
	})
}

// requireSendWaitWaits fills stream's one slot, which SendWait takes at once.
func requireSendWaitWaits(t *testing.T, stream *liveSubscriptionStream, ctx context.Context) {
	t.Helper()
	if err := stream.SendWait(ctx, "fills the queue"); err != nil {
		t.Fatalf("SendWait with room answered %v", err)
	}
}

func sendWaitInBackground(stream *liveSubscriptionStream, ctx context.Context) <-chan error {
	returned := make(chan error, 1)
	go func() { returned <- stream.SendWait(ctx, "waits for room") }()
	return returned
}

func requireNoReturn(t *testing.T, returned <-chan error) {
	t.Helper()
	select {
	case err := <-returned:
		t.Fatalf("SendWait returned %v with no room in the queue", err)
	case <-time.After(100 * time.Millisecond):
	}
}

// awaitReturn answers what SendWait returned. Its one bound is the test binary's deadline
// (testwait.Receive).
func awaitReturn(t *testing.T, returned <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "SendWait's return", returned)
}

// contextBoundSubscription relies on the socket's context alone, as a test of the socket's end: its
// goroutine ends only when the context start gave it ends, and its stop waits for that goroutine
// and cancels nothing of its own. No real view's stop is written so; each cancels its own context.
type contextBoundSubscription struct{ done chan struct{} }

func (s *contextBoundSubscription) stop() { <-s.done }

// Every way a socket ends, the page's close and the server's 4001 among them, ends the context its
// subscriptions run on before the socket waits for them, so a subscription that ends on that
// context alone ends, and the socket's handler returns.
func TestASubscriptionsContextEndsWhenItsSocketEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, rig *liveSocketRig, client *socketClient){
		"the page closes it": func(t *testing.T, _ *liveSocketRig, client *socketClient) {
			closing := gws.FormatCloseMessage(gws.CloseGoingAway, "")
			// A zero deadline is none: the close frame's write waits for the connection alone, and
			// the test binary's deadline bounds it.
			if err := client.conn.WriteControl(gws.CloseMessage, closing, time.Time{}); err != nil {
				t.Fatalf("the page's close: %v", err)
			}
		},
		"the rotate hook closes it": func(t *testing.T, rig *liveSocketRig, _ *socketClient) {
			if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/live/_test/rotate", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("POST /api/v1/live/_test/rotate: status=%d body=%s", response.Code, response.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			started := make(chan *contextBoundSubscription, 1)
			// release ends the goroutine only once the test is over, so a socket that never ends its
			// subscriptions' context fails the test rather than hanging the cleanups, which wait for
			// every socket's handler.
			release := make(chan struct{})
			bound := liveKind{resumes: true, start: func(ctx context.Context, _ liveStreamer, _ string, _ LiveView, _ *EventsLiveResume) (liveSubscription, *LiveError) {
				running := &contextBoundSubscription{done: make(chan struct{})}
				go func() {
					defer close(running.done)
					select {
					case <-ctx.Done():
					case <-release:
					}
				}()
				started <- running
				return running, nil
			}}
			rig := newLiveSocketRig(t, testServerOptions{testHooks: true, liveKinds: map[string]liveKind{liveEventsView: bound}}, nil)
			t.Cleanup(func() { close(release) })
			client := rig.dial(t, asUser("alice"))
			client.send(t, liveSubscribe("e", eventsView(), ""))
			testwait.Receive(t, "the events subscription's start", started)

			end(t, rig, client)
			returned := make(chan struct{})
			go func() {
				rig.served.liveSockets.wait()
				close(returned)
			}()
			testwait.Receive(t, "the socket's handler to return once the socket ended: its subscription's context ends, so its stop returns", returned)
		})
	}
}
