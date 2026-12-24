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

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type fakeLiveKind struct {
	frames  int
	pad     int
	started chan *fakeLiveSubscription
}

func newFakeLiveKind(frames, pad int) *fakeLiveKind {
	return &fakeLiveKind{frames: frames, pad: pad, started: make(chan *fakeLiveSubscription, 256)}
}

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

func (k *fakeLiveKind) next(t *testing.T, what string) *fakeLiveSubscription {
	t.Helper()
	return testwait.Receive(t, "a subscription started: "+what, k.started)
}

func (k *fakeLiveKind) none(t *testing.T, what string) {
	t.Helper()
	select {
	case running := <-k.started:
		t.Fatalf("%s: started %q", what, running.sub)
	default:
	}
}

type fakeLiveSubscription struct {
	sub         string
	view        LiveView
	resume      *EventsLiveResume
	holdsPerson bool
	cancel      context.CancelFunc
	done        chan struct{}
	err         error
	sent        atomic.Int64
	stops       atomic.Int32
	firstQueued chan struct{}
	goroutine   chan uint64
}

func (f *fakeLiveSubscription) stop() {
	f.stops.Add(1)
	f.cancel()
	<-f.done
}

func (f *fakeLiveSubscription) ended(t *testing.T) error {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("subscription %q to stop running", f.sub), f.done)
	return f.err
}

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

	client.send(t, deliverySubscribe("over-d", livePipelineView(nil)))
	client.refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
	client.send(t, liveSubscribe("over-e", eventsView(), ""))
	client.refusal(t, "over-e", "TOO_MANY_SUBSCRIPTIONS")
	sendMarker(t, client)
	events.none(t, "a subscribe past the cap")
	if held := hubSubs(rig.served.deliveryHub); held != deliveryViews {
		t.Fatalf("the hub holds %d subscriptions, want the %d under the cap", held, deliveryViews)
	}

	client.send(t, liveSubscribe("e0", eventsView(), ""))
	events.next(t, "e0's replacement")
	if err := running["e0"].ended(t); !errors.Is(err, context.Canceled) && err != nil {
		t.Fatalf("the replaced e0 ended with %v", err)
	}

	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "e1"})
	running["e1"].ended(t)
	client.send(t, liveSubscribe("over-e", eventsView(), ""))
	events.next(t, "over-e, once e1 left")
	client.send(t, deliverySubscribe("over-d", livePipelineView(nil)))
	client.refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
}

func TestARepeatedSubReplacesAnotherKind(t *testing.T) {
	t.Parallel()
	events := newFakeLiveKind(-1, 512)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		liveKinds: map[string]liveKind{liveEventsView: events.kind(true)},
	}, held.listen)
	recomputes := observeHubRecomputes(rig.served.deliveryHub)
	client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice"))

	held.hold(t)
	client.send(t, liveSubscribe("x", eventsView(), ""))
	first := events.next(t, "x's events subscription")
	socket := rig.sockets(t, 1)[0]
	held.waitHeld(t, socket)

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
	waitUntil(t, "the writer takes x's last frames off the stream queue", func() bool { return len(socket.stream) == 0 })
	sendMarker(t, client)
	if held := hubSubs(rig.served.deliveryHub); held != 1 {
		t.Fatalf("the hub holds %d subscriptions, want x's", held)
	}

	client.send(t, liveSubscribe("x", eventsView(), ""))
	second := events.next(t, "x's second events subscription")
	client.event(t, "x")
	if held := hubSubs(rig.served.deliveryHub); held != 0 {
		t.Fatalf("the hub holds %d subscriptions once an events subscription took x's place, want none", held)
	}

	client.send(t, liveSubscribe("x", eventsView(), ""))
	events.next(t, "x's third events subscription")
	if err := second.ended(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("the replaced events subscription's SendWait answered %v, want its context's end", err)
	}
	if stops := second.stops.Load(); stops != 1 {
		t.Fatalf("the replaced events subscription was stopped %d times, want once", stops)
	}
}

func TestAReplacedDeliveryViewsAnswerGoesOutBeforeItsReplacementsFrames(t *testing.T) {
	t.Parallel()
	const rounds = 40
	events := newFakeLiveKind(1, 0)
	rig := newLiveSocketRig(t, testServerOptions{
		liveKinds:           map[string]liveKind{liveEventsView: events.kind(true)},
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	recomputes := observeHubRecomputes(rig.served.deliveryHub)
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	writer.holdNext()
	client := rig.dialBuild(t, "dev", asUser("alice"))
	socket := rig.sockets(t, 1)[0]
	writer.waitHeld(t)

	client.send(t, deliverySubscribe("kept", livePipelineView(nil)))
	recomputes.awaitQueued(t, "the hub answers kept", socket, 1)
	writer.holdNext()
	writer.release()
	writer.waitHeld(t)
	client.refusal(t, "kept", "DELIVERY_NOT_CONFIGURED")

	for round := range rounds {
		sub := "x" + strconv.Itoa(round)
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
	if took := writer.streamFirst.Load(); took == 0 {
		t.Fatalf("in none of %d rounds did the writer's pick take the replacement's event ahead of the hub's answer", rounds)
	} else {
		t.Logf("the writer's pick took the replacement's event ahead of the hub's answer in %d of %d rounds", took, rounds)
	}
}

type idleWriterHold struct {
	armed       atomic.Bool
	held        chan struct{}
	resume      chan struct{}
	done        chan struct{}
	streamFirst atomic.Int32
}

func newIdleWriterHold(t *testing.T) *idleWriterHold {
	writer := &idleWriterHold{held: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{})}
	testcleanup.Add(t, func() { close(writer.done) })
	return writer
}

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

func (writer *idleWriterHold) waitHeld(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the writer held at a look that found nothing waiting", writer.held)
}

func (writer *idleWriterHold) release() { writer.resume <- struct{}{} }

type hubRecomputes struct {
	mu    sync.Mutex
	ended chan struct{}
}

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
	sendMarker(t, client)
	events.none(t, "an events view with a resume of another shape")
	agent.none(t, "an agent view with a resume")
	if held := hubSubs(rig.served.deliveryHub); held != 0 {
		t.Fatalf("the hub holds %d subscriptions after a delivery view with an events resume", held)
	}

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

// If this test fails because it is brittle, delete it.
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

func TestASlowStreamWaitsAndNeverClosesTheSocket(t *testing.T) {
	t.Parallel()
	const frames = 400
	events := newFakeLiveKind(frames, 512)
	held := &heldWrites{}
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

		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "x"})
		if err := running.ended(t); !errors.Is(err, context.Canceled) {
			t.Fatalf("SendWait answered %v once x was unsubscribed, want its context's end", err)
		}
	})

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

const sendWaitIdleWhy = "SendWait arms no timer of its own, and the socket's timer that ends a full stream queue is the " +
	"writer's write deadline, liveSocketWriteWait: a page that reads nothing holds the queue full until a write gives up " +
	"there and the socket ends. A SendWait that gave up at a timer of its own up to that wait would end a slow page's " +
	"subscription while its socket lives, and twice that wait outlasts such a timer"

func requireNoReturn(t testing.TB, returned <-chan error) {
	t.Helper()
	testwait.Idle(t, 2*liveSocketWriteWait, sendWaitIdleWhy)
	select {
	case err := <-returned:
		t.Fatalf("SendWait returned %v with no room in the queue", err)
	default:
	}
}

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
<<<<<<< ours
||||||| base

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
=======

type contextBoundSubscription struct{ done chan struct{} }

func (s *contextBoundSubscription) stop() { <-s.done }

// If this test fails because it is brittle, delete it.
func TestASubscriptionsContextEndsWhenItsSocketEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, rig *liveSocketRig, client *socketClient){
		"the page closes it": func(t *testing.T, _ *liveSocketRig, client *socketClient) {
			closing := gws.FormatCloseMessage(gws.CloseGoingAway, "")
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
>>>>>>> theirs
