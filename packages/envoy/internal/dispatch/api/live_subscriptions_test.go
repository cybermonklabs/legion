package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	running := &fakeLiveSubscription{
		sub: sub, view: view, resume: resume, holdsPerson: stream.Holds(model.ScopePerson), cancel: cancel,
		done: make(chan struct{}), firstQueued: make(chan struct{}), goroutine: make(chan uint64, 1),
	}
	event := json.RawMessage(`{"pad":"` + strings.Repeat("x", k.pad) + `"}`)
	go func() {
		defer close(running.done)
		running.goroutine <- goroutinetest.ID()
		for n := 1; k.frames < 0 || n <= k.frames; n++ {
			if err := stream.SendWait(ctx, LiveEventFrame{Type: "event", Sub: sub, ID: strconv.Itoa(n), Event: event}); err != nil {
				running.err = err
				return
			}
			running.sent.Add(1)
			if n == 1 {
				close(running.firstQueued)
			}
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

// none fails when the kind has started a subscription the test has not taken. It reads started
// without a wait, so its caller calls it only once the socket has answered a frame the page sent
// after the ones that must start nothing (sendMarker): the read loop handles the page's frames one
// at a time, and a kind's start hands what it started to started before it returns (subscribeLive
// calls other.start as it handles the frame; fakeLiveKind.start), so by then started holds every
// subscription those frames started.
func (k *fakeLiveKind) none(t *testing.T, what string) {
	t.Helper()
	select {
	case running := <-k.started:
		t.Fatalf("%s: started %q", what, running.sub)
	default:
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
	// firstQueued closes once the subscription's first frame is on the stream queue: its first
	// SendWait has answered nil.
	firstQueued chan struct{}
	// goroutine receives the id of the subscription's goroutine (goroutinetest.ID) as it starts.
	goroutine chan uint64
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

// sendMarker sends the page's marker, a frame the socket refuses having done nothing else (an
// unsubscribe that names no sub, which liveSocketFrame answers INVALID_FRAME for ""), and reads its
// refusal as the next frame but a heartbeat. The read loop handles the page's frames one at a time,
// in order (serveLiveSocket's loop returns from liveSocketFrame before it reads the next frame),
// and queues the marker's refusal on the hub's queue (Send) as it handles the marker. So once the
// refusal has arrived, the read loop had finished with every frame the page sent before the marker
// when it queued the refusal: whatever those frames started has started, the hub holds what they
// left it, and every frame on the hub's queue ahead of the refusal has arrived ahead of it.
func sendMarker(t *testing.T, client *socketClient) {
	t.Helper()
	client.send(t, LiveUnsubscribe{Type: "unsubscribe"})
	client.refusal(t, "", "INVALID_FRAME")
}

func TestASubscriptionPastTheCapIsRefused(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{liveEventsView: events.kind(true)}}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))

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

	// One more, of either kind, is refused, and starts nothing: once the marker that follows them
	// is answered, the read loop has handled both.
	client.send(t, deliverySubscribe("over-d", livePipelineView(nil)))
	client.refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
	client.send(t, liveSubscribe("over-e", eventsView(), ""))
	client.refusal(t, "over-e", "TOO_MANY_SUBSCRIPTIONS")
	sendMarker(t, client)
	events.none(t, "a subscribe past the cap")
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
	client := rig.dialBuild(t, "dev", asUser("alice"))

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
	// The page reads nothing until the writer is let go, so it would answer no ping until then. The
	// heartbeat's ping and the pong deadline, two heartbeats after the open, run on fakes no one
	// moves (liveSocketPingClock, liveSocketClock): no ping goes out, and no pong deadline ends the
	// socket on the wall clock, however long that takes.
	rig := newLiveSocketRig(t, testServerOptions{
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{liveEventsView: events.kind(true)},
	}, held.listen)
	recomputes := observeHubRecomputes(rig.served.deliveryHub)
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))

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
	recomputes.awaitQueued(t, "the hub answers x", socket, 1)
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
	// x's subscription has ended (first.ended), so the frames it left on the stream queue are the
	// last of x's. The writer takes each off that queue and writes it, or passes over it, before it
	// picks its next frame, and keeps none back for a hub frame, since the hub's queue holds nothing
	// once the hub's answer is written. So once the stream queue is empty, every frame of x's the
	// writer wrote is on the connection ahead of the marker's refusal, which the read loop queues
	// only after that: a frame of x's that followed the hub's answer arrives where the marker's
	// refusal is due.
	waitUntil(t, "the writer takes x's last frames off the stream queue", func() bool { return len(socket.stream) == 0 })
	sendMarker(t, client)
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
//
// One more delivery view, held through every round, keeps the hub's generation running between
// the rounds: without it each round's replacement dropped the hub's last sub, which stops the
// generation (dropLocked), and the next round's subscribe started another, which dials a listener
// connection of its own before it answers. Each wait reads again at the change it waits for, not at
// the shared wait's pace: the hub's queue at each recompute's end (hubRecomputes), and the stream
// at the replacing subscription's first send (firstQueued).
func TestAReplacedDeliveryViewsAnswerGoesOutBeforeItsReplacementsFrames(t *testing.T) {
	t.Parallel()
	const rounds = 40
	events := newFakeLiveKind(1, 0)
	rig := newLiveSocketRig(t, testServerOptions{
		liveKinds: map[string]liveKind{liveEventsView: events.kind(true)},
		// The heartbeat's ping runs on a fake no one moves (liveSocketPingClock), so no heartbeat
		// takes one of the writer's turns while the test holds it, however long the rounds take.
		// With no ping the page sends no pong, so the pong deadline, two heartbeats after the open,
		// runs on a fake no one moves too (liveSocketClock), and never ends the socket on the wall
		// clock.
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	recomputes := observeHubRecomputes(rig.served.deliveryHub)
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	writer.holdNext()
	client := rig.dialBuild(t, "dev", asUser("alice"))
	socket := rig.sockets(t, 1)[0]
	writer.waitHeld(t)

	// The delivery view held through every round, answered and written before the first.
	client.send(t, deliverySubscribe("kept", livePipelineView(nil)))
	recomputes.awaitQueued(t, "the hub answers kept", socket, 1)
	writer.holdNext()
	writer.release()
	writer.waitHeld(t)
	client.refusal(t, "kept", "DELIVERY_NOT_CONFIGURED")

	for round := range rounds {
		sub := "x" + strconv.Itoa(round)
		// The writer is held after a look that found nothing waiting. The hub answers a delivery
		// view under sub (delivery is not configured), and then an events subscription takes sub
		// and queues its first event.
		client.send(t, deliverySubscribe(sub, livePipelineView(nil)))
		recomputes.awaitQueued(t, "the hub answers "+sub, socket, 1)
		client.send(t, liveSubscribe(sub, eventsView(), ""))
		running := events.next(t, sub+"'s events subscription")
		testwait.Receive(t, sub+"'s first event on the stream", running.firstQueued)
		if streamed := len(socket.stream); streamed != 1 {
			t.Fatalf("round %d: the stream holds %d frames once %s's events subscription queued its first event, want that event alone", round, streamed, sub)
		}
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
	testcleanup.Add(t, func() { close(writer.done) })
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

// hubRecomputes is told of the end of each of the hub's recomputes (deliveryHub.observe's
// "recompute end", which the hub notes once the recompute's answers are on their sockets' queues),
// so a wait for an answer on a socket's hub queue reads that queue again at each end. A subscribe
// to a view the hub holds no answer for, as for one whose read it refused, is answered so:
// Subscribe marks the view, and its recompute sends the snapshot, or the refusal its read
// answered, such as DELIVERY_NOT_CONFIGURED.
type hubRecomputes struct {
	mu sync.Mutex
	// ended closes at the next recompute's end.
	ended chan struct{}
}

// observeHubRecomputes sets hub's observe. A test calls it before its first socket opens: the hub's
// goroutines, which read observe, start at its first subscribe.
func observeHubRecomputes(hub *deliveryHub) *hubRecomputes {
	recomputes := &hubRecomputes{ended: make(chan struct{})}
	hub.observe = func(note deliveryHubNote) {
		if note.what != "recompute end" {
			return
		}
		recomputes.mu.Lock()
		defer recomputes.mu.Unlock()
		close(recomputes.ended)
		recomputes.ended = make(chan struct{})
	}
	return recomputes
}

// awaitQueued waits until socket's hub queue holds n frames, reading it again at each recompute's
// end (testwait.UntilChanged). Its one bound is the test binary's deadline, and its failure names
// the count it last read.
func (recomputes *hubRecomputes) awaitQueued(t *testing.T, what string, socket *liveSocket, n int) {
	t.Helper()
	testwait.UntilChanged(t, what, func() (int, bool, <-chan struct{}) {
		recomputes.mu.Lock()
		ended := recomputes.ended
		recomputes.mu.Unlock()
		queued := len(socket.queue)
		return queued, queued == n, ended
	})
}

func TestAResumeOfTheWrongShapeIsAnInvalidFrame(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(0, 0)
	agent := newFakeLiveKind(0, 0)
	rig := newLiveSocketRig(t, testServerOptions{liveKinds: map[string]liveKind{
		liveEventsView: events.kind(true),
		liveAgentView:  agent.kind(false),
	}}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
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
	// Once the marker that follows them is answered, the read loop has handled every one.
	sendMarker(t, client)
	events.none(t, "an events view with a resume of another shape")
	agent.none(t, "an agent view with a resume")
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
		build       string
		header      http.Header
		holdsPerson bool
	}{
		"a person signed in":      {"dev", asUser("alice"), true},
		"the deployment's bearer": {"", withBearer("agent-token"), false},
	} {
		client := rig.dialBuild(t, test.build, test.header)
		client.send(t, liveSubscribe("e", eventsView(), ""))
		if started := events.next(t, name+"'s events subscription"); started.holdsPerson != test.holdsPerson {
			t.Errorf("%s: the subscription's stream says Holds(person) = %t, want %t", name, started.holdsPerson, test.holdsPerson)
		}
	}
}

// A page that reads nothing holds back an events subscription, which waits for room in the stream
// queue rather than dropping frames or closing the socket; once the page reads again it is sent
// every frame, in order. The writer is held inside its first write, as a page that reads nothing
// holds it (heldWrites, whose held write's deadline moves on by the hold), so no write deadline
// runs out while the page reads nothing, however long the steps before its read take.
func TestASlowStreamWaitsAndNeverClosesTheSocket(t *testing.T) {
	t.Parallel()
	const frames = 400
	events := newFakeLiveKind(frames, 512)
	held := &heldWrites{}
	// The page answers no ping while it reads nothing. The heartbeat's ping and the pong deadline,
	// two heartbeats after the open, run on fakes no one moves (liveSocketPingClock,
	// liveSocketClock): no ping goes out, and no pong deadline ends the socket on the wall clock,
	// however long the steps before its read take.
	rig := newLiveSocketRig(t, testServerOptions{
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{liveEventsView: events.kind(true)},
	}, held.listen)
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))
	held.hold(t)
	client.send(t, liveSubscribe("slow", eventsView(), ""))
	running := events.next(t, "the slow events subscription")
	goroutine := testwait.Receive(t, "the slow subscription's goroutine id", running.goroutine)
	socket := rig.sockets(t, 1)[0]
	held.waitHeld(t, socket)

	// The held writer took the first frame, and the stream queue holds as many after it as it can:
	// a subscription that waits for room has queued those and no more, and its goroutine is parked
	// in SendWait's select for the next, which it leaves only once the writer takes a frame, the
	// subscription stops or the socket ends. One that did not wait would go on queueing, and the
	// wait fails at once on a count past that room, or on the goroutine's return.
	holds := 1 + int64(cap(socket.stream))
	awaitParked(t, "the slow subscription's goroutine", goroutine, "select", "api.(*liveSubscriptionStream).SendWait", func() string {
		select {
		case <-running.done:
			return fmt.Sprintf("the slow subscription's goroutine returned, SendWait answering %v, where it was to wait for room", running.err)
		default:
		}
		if sent := running.sent.Load(); sent > holds {
			return fmt.Sprintf("the subscription queued %d frames while the page read nothing, past the %d the held writer and the stream queue hold: it never waited", sent, holds)
		}
		return ""
	})
	if sent := running.sent.Load(); sent > holds {
		t.Fatalf("the subscription queued %d frames while the page read nothing, past the %d the held writer and the stream queue hold: it never waited", sent, holds)
	} else if sent < holds {
		t.Fatalf("the subscription waited for room having queued %d frames, short of the %d the held writer and the stream queue hold", sent, holds)
	}
	if socket.overflowed() {
		t.Fatal("a full stream queue overflowed the socket")
	}

	client.read()
	held.release()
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
		// The page never reads, so it would answer no ping. The heartbeat's ping and the pong
		// deadline, two heartbeats after the open, run on fakes no one moves (liveSocketPingClock,
		// liveSocketClock): no ping goes out, and no pong deadline ends the socket on the wall clock,
		// however long the steps take.
		rig := newLiveSocketRig(t, testServerOptions{
			liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			liveKinds: map[string]liveKind{liveEventsView: events.kind(true)},
		}, held.listen)
		client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))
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

	// The next two do no socket I/O and start no goroutine but SendWait's, so each runs in a
	// testing/synctest bubble, where an absence is read once every goroutine of the bubble is
	// durably blocked.
	t.Run("its context ends", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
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
	})

	t.Run("the socket ends", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			// The socket's end ends the subscription's context too, which derives from the socket's,
			// and SendWait answers the socket's end whichever of the two it sees first.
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
	})
}

// requireSendWaitWaits fills stream's one slot, which SendWait takes at once.
func requireSendWaitWaits(t testing.TB, stream *liveSubscriptionStream, ctx context.Context) {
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

// sendWaitIdleWhy is why requireNoReturn leaves the bubble idle for twice liveSocketWriteWait.
const sendWaitIdleWhy = "SendWait arms no timer of its own, and the socket's timer that ends a full stream queue is the " +
	"writer's write deadline, liveSocketWriteWait: a page that reads nothing holds the queue full until a write gives up " +
	"there and the socket ends. A SendWait that gave up at a timer of its own up to that wait would end a slow page's " +
	"subscription while its socket lives, and twice that wait outlasts such a timer"

// requireNoReturn fails when SendWait, called with no room in the queue, has returned once the
// test's synctest bubble has been left to itself for twice liveSocketWriteWait on its clock
// (testwait.Idle). It runs on a goroutine of the bubble.
func requireNoReturn(t testing.TB, returned <-chan error) {
	t.Helper()
	testwait.Idle(t, 2*liveSocketWriteWait, sendWaitIdleWhy)
	select {
	case err := <-returned:
		t.Fatalf("SendWait returned %v with no room in the queue", err)
	default:
	}
}

// awaitReturn answers what SendWait returned once every other goroutine of the test's synctest
// bubble is durably blocked or has returned (synctest.Wait), and fails when SendWait has not
// returned by then. It runs on a goroutine of the bubble.
func awaitReturn(t testing.TB, returned <-chan error) error {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-returned:
		return err
	default:
		t.Fatal("SendWait had not returned once every other goroutine of the bubble was blocked")
		return nil
	}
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
			testcleanup.Add(t, func() { close(release) })
			client := rig.dialBuild(t, "dev", asUser("alice"))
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
