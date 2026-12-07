package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A live socket's subscriptions. Each subscribe frame names its subscription by a sub id of the
// page's own and dispatches on its view's kind: a delivery view (timeline, measures, pipeline)
// goes to the delivery hub, which holds the subscription and sends its frames through the socket's
// queue; any other kind the server serves (liveKinds: the events view, an agent view) starts a
// liveSubscription, which runs on a goroutine of its own and waits for room in the socket's stream
// queue. The read loop never waits on a subscription: it starts one and returns, and stops one
// beside itself.
//
// The socket holds at most contracts.LiveSocketMaxSubscriptions, of every kind; one more is
// refused TOO_MANY_SUBSCRIPTIONS and starts nothing. A delivery view the hub ended on its own (an
// access change, deliveryHub.End) holds no place from the next frame the read loop takes on
// (liveSocket.letGoOfHubEnded). A subscribe for a sub the socket holds replaces it, whatever its
// kind. Every subscription ends when the socket does.

// errLiveSocketClosed is what SendWait answers once the socket has ended.
var errLiveSocketClosed = errors.New("dispatch: the live socket closed")

// liveSubscription is one events or agent subscription, running on a goroutine of its own. stop
// ends it: it cancels the subscription's context and returns once the goroutine has returned,
// unless the server has reached its exit deadline and the subscription is an agent view. The
// socket calls stop once, beside its read loop when the page unsubscribes or replaces the sub, or
// as the socket ends; the subscription may already have ended on its own.
type liveSubscription interface{ stop() }

// liveStreamer is what an events or agent subscription writes through, and what it reads its
// caller's sight through (liveSight).
type liveStreamer interface {
	// SendWait queues frame on the stream queue, waiting for room; it returns errLiveSocketClosed
	// once the socket has ended, which ends ctx too, and otherwise ctx's error once ctx (the
	// subscription's own) ends.
	SendWait(ctx context.Context, frame any) error
	// Holds reports whether the caller's credential holds one OAuth scope, as the socket kept
	// that credential at the upgrade: the gate a view only a person's credential may watch uses,
	// since gateRouteScopes gates a route and no frame carries a credential.
	Holds(scope string) bool
	// Taken returns once the page has been written every frame the subscription queued before the
	// call; it answers the socket's or ctx's end as SendWait does.
	Taken(ctx context.Context) error
	// Viewing is ctx under the viewer the subscription reads as now: the one its socket holds,
	// which the socket resolves again as access changes (refreshSight).
	Viewing(ctx context.Context) context.Context
	// SeesEveryProject reports whether the viewer the subscription reads as now sees every project
	// (model.Viewer.SeesEveryProject), so nothing it is sent needs a read of what it may see.
	SeesEveryProject(ctx context.Context) bool
	// Moved is the channel that closes once the socket takes a viewer that sees otherwise than the
	// one it holds now (sightMoved).
	Moved() <-chan struct{}
	// Refresh resolves the socket's caller again (refreshSight) at event, one that can move what a
	// caller sees, or nil where nothing relayed asked. A read that fails closes the socket and is
	// answered.
	Refresh(ctx context.Context, event *model.Event) error
}

// runningSubscription is an events or agent subscription whose whole life runs on a goroutine of
// its own. The socket stops it while it stays open (unsubscribe or replacement) as well as when
// it ends. An agent subscription still in a NATS call can outlive the shutdown's wait for it.
type runningSubscription struct {
	cancel    context.CancelFunc
	done      chan struct{}
	agentExit *natsExitWait
}

func (running *runningSubscription) stop() {
	running.cancel()
	if running.agentExit == nil {
		<-running.done
		return
	}
	select {
	case <-running.done:
	case <-running.agentExit.ctx.Done():
		// If both are ready, the subscription has returned and is not left running.
		select {
		case <-running.done:
		default:
			running.agentExit.abandonedSubscriptions.Add(1)
		}
	}
}

// natsExitWait is the shutdown-only cutoff for agent subscriptions and queued-message
// publishes. It stays armed after the background joins: a synchronous request can still be
// running when those joins return.
type natsExitWait struct {
	ctx                    context.Context
	expire                 context.CancelFunc
	abandonedSubscriptions atomic.Int64
}

func (exit *natsExitWait) arm(deadline time.Time) {
	if deadline.IsZero() {
		return
	}
	if left := time.Until(deadline); left > 0 {
		time.AfterFunc(left, exit.expire)
		return
	}
	exit.expire()
}

// runSubscription runs life on a goroutine of its own, on a context of its own derived from ctx,
// and returns the running subscription at once.
func runSubscription(ctx context.Context, life func(ctx context.Context)) *runningSubscription {
	ctx, cancel := context.WithCancel(ctx)
	running := &runningSubscription{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(running.done)
		defer cancel()
		life(ctx)
	}()
	return running
}

// liveKind is one view kind a live socket serves beside the delivery views.
type liveKind struct {
	// resumes is whether the kind takes a resume, an EventsLiveResume; a kind that does not (an
	// agent view) refuses any.
	resumes bool
	// start checks the view, and either refuses it with an error frame (whose sub the socket sets)
	// having started nothing, or starts the subscription's goroutine and returns at once. The
	// goroutine writes the subscription's frames, each naming sub, through stream until ctx ends.
	// ctx ends when the socket does, however it ends, before the socket waits for stop, and it
	// carries a pool mark of the subscription's own (store.ForConcurrentRead), so it may read the
	// database beside the socket's other subscriptions; resume is nil when the page sent none.
	start func(ctx context.Context, stream liveStreamer, sub string, view LiveView, resume *EventsLiveResume) (liveSubscription, *LiveError)
}

// liveSub is one subscription a socket holds. A delivery view's is the hub's, and its streamed is
// nil; an events or agent subscription's is streamed.
type liveSub struct {
	streamed *streamedLiveSub
}

// streamedLiveSub is an events or agent subscription a socket holds: what runs it, never nil, and
// the stream it writes through.
type streamedLiveSub struct {
	running liveSubscription
	stream  *liveSubscriptionStream
}

// liveSubscriptionStream is the liveStreamer one events or agent subscription writes through.
// Every frame it queues carries it, so the writer passes over the frames of a subscription that
// has stopped: none of them follows what replaced it. server resolves its socket's caller again
// (Refresh).
type liveSubscriptionStream struct {
	server  *server
	socket  *liveSocket
	stopped atomic.Bool
}

// liveStreamFrame is one frame on a socket's stream queue, with the subscription that queued it.
// One whose taken is set carries no frame: the writer closes taken as it reaches it, once every
// frame queued before it has gone out to the page (Taken).
type liveStreamFrame struct {
	from  *liveSubscriptionStream
	frame any
	taken chan struct{}
}

func (stream *liveSubscriptionStream) SendWait(ctx context.Context, frame any) error {
	return stream.queue(ctx, liveStreamFrame{from: stream, frame: frame})
}

// queue puts queued on the socket's stream queue, waiting for room, until ctx or the socket ends.
func (stream *liveSubscriptionStream) queue(ctx context.Context, queued liveStreamFrame) error {
	if err := stream.ended(ctx); err != nil {
		return err
	}
	select {
	case stream.socket.stream <- queued:
		return nil
	case <-ctx.Done():
	case <-stream.socket.closed:
	}
	return stream.ended(ctx)
}

// ended is errLiveSocketClosed once the socket has ended, whose end ends ctx too, so SendWait
// answers a socket's end the same way whichever it saw first; otherwise it is ctx's error.
func (stream *liveSubscriptionStream) ended(ctx context.Context) error {
	select {
	case <-stream.socket.closed:
		return errLiveSocketClosed
	default:
		return ctx.Err()
	}
}

// Taken returns once the page has been written every frame this stream queued before the call:
// it queues a mark behind them, waiting for room as SendWait does, and waits for the writer to
// reach it (liveStreamFrame.taken). It answers as SendWait does once ctx or the socket ends.
func (stream *liveSubscriptionStream) Taken(ctx context.Context) error {
	taken := make(chan struct{})
	if err := stream.queue(ctx, liveStreamFrame{from: stream, taken: taken}); err != nil {
		return err
	}
	select {
	case <-taken:
		return nil
	case <-ctx.Done():
	case <-stream.socket.closed:
	}
	return stream.ended(ctx)
}

func (stream *liveSubscriptionStream) Holds(scope string) bool { return stream.socket.holds(scope) }

func (stream *liveSubscriptionStream) Viewing(ctx context.Context) context.Context {
	viewer, _ := stream.socket.currentSight()
	return store.WithViewer(ctx, viewer)
}

func (stream *liveSubscriptionStream) SeesEveryProject(context.Context) bool {
	viewer, _ := stream.socket.currentSight()
	return viewer.SeesEveryProject()
}

func (stream *liveSubscriptionStream) Moved() <-chan struct{} {
	_, moved := stream.socket.currentSight()
	return moved
}

func (stream *liveSubscriptionStream) Refresh(ctx context.Context, event *model.Event) error {
	return stream.server.refreshSight(ctx, stream.socket, event)
}

// liveSight is what one events or agent subscription reads under: the viewer its stream reads as
// now, which the socket resolves again as access changes (refreshSight), and moved, which closes
// once the socket's sight moves past the one the subscription started on; the subscription then
// ends (behind), and its page subscribes again under the sight the socket holds by then.
type liveSight struct {
	liveStreamer
	moved <-chan struct{}
}

// sightOf is the sight a subscription that writes through stream starts on.
func sightOf(stream liveStreamer) liveSight {
	return liveSight{liveStreamer: stream, moved: stream.Moved()}
}

// hasMoved reports whether the socket's sight has moved past the one the subscription started on.
func (sight liveSight) hasMoved() bool {
	select {
	case <-sight.moved:
		return true
	default:
		return false
	}
}

// refreshAt resolves the socket's caller again (Refresh) at event, one that can move what a caller
// sees, or nil where nothing relayed asked, and reports whether the subscription goes on: false
// once its sight has moved, or the read failed, which closed the socket.
func (sight liveSight) refreshAt(ctx context.Context, event *model.Event) bool {
	return sight.Refresh(ctx, event) == nil && !sight.hasMoved()
}

// countedSince is since where the gap a resume stands behind is counted beside the log's shape, on
// the system store, which counts every event of the gap (eventSubscriptionCheck): for a viewer that
// sees every project. Any other viewer's gap is counted under that viewer (replayThrough), and
// countedSince is nil.
func (sight liveSight) countedSince(ctx context.Context, since *int64) *int64 {
	if sight.SeesEveryProject(ctx) {
		return since
	}
	return nil
}

// subscribeLive answers one subscribe frame: it starts the subscription the frame's view's kind
// names in place of any the socket holds under the frame's sub, or answers the error frame refusing
// it. A frame the socket refuses itself (no sub, a kind it does not serve, a resume of another
// kind's shape, a sub past the cap) changes nothing. Otherwise the subscription the sub held ends
// first, so a refusal from the hub or the kind leaves the sub holding nothing; but a delivery view
// in a delivery view's place is the hub's to replace, and the hub keeps the earlier one when it
// refuses the new, as it always has.
//
// Every subscription starts on what the caller sees as it starts: the socket resolves its caller
// again first (refreshSight), and a read that fails closes the socket and starts nothing. A
// delivery view is keyed by that sight (deliverySubscription.Viewer), under the socket's lock on
// its sight, so an access change resolved beside it ends the view only once the hub holds it.
func (s *server) subscribeLive(socket *liveSocket, frame LiveSubscribe) {
	sub := frame.Sub
	if sub == "" {
		socket.Send(liveRefusal("", "INVALID_FRAME", "a subscribe frame names its sub"))
		return
	}
	kind := frame.View.Kind
	_, delivery := deliveryLiveKinds[kind]
	other, served := s.liveKinds[kind]
	if !delivery && !served {
		socket.Send(liveRefusal(sub, "INVALID_FRAME", "view.kind "+strconv.Quote(kind)+" is not a view this socket serves"))
		return
	}
	var deliveryResume *DeliveryLiveResume
	var eventsResume *EventsLiveResume
	var err error
	switch {
	case delivery:
		if frame.View.SessionID != nil {
			socket.Send(liveRefusal(sub, "INVALID_FRAME", "a "+kind+" view names no session_id"))
			return
		}
		deliveryResume, err = decodeLiveResume[DeliveryLiveResume](frame.Resume)
	case other.resumes:
		eventsResume, err = decodeLiveResume[EventsLiveResume](frame.Resume)
	case hasLiveResume(frame.Resume):
		err = errors.New("view.kind " + strconv.Quote(kind) + " takes no resume")
	}
	if err != nil {
		socket.Send(liveRefusal(sub, "INVALID_FRAME", "a subscribe frame's resume: "+err.Error()))
		return
	}
	held := socket.subs[sub]
	if held == nil && len(socket.subs) >= contracts.LiveSocketMaxSubscriptions {
		socket.Send(liveRefusal(sub, "TOO_MANY_SUBSCRIPTIONS", fmt.Sprintf(
			"a socket holds at most %d subscriptions; unsubscribe one before subscribing another", contracts.LiveSocketMaxSubscriptions)))
		return
	}

	if delivery {
		if held != nil && held.streamed != nil {
			s.endLive(socket, sub, held)
		}
		socket.refreshing.Lock()
		viewer, err := s.refreshSightLocked(socket.ctx, socket, nil)
		// The subs of the views this resolution or an earlier one had the hub end go before the
		// hub takes this view, so a signal sent from here on is of an end that ends this view too.
		socket.letGoOfHubEnded()
		subscribed := err == nil && s.deliveryHub.Subscribe(socket, deliverySubscription{
			Sub: sub, View: frame.View.DeliveryLiveView, Resume: deliveryResume, Viewer: &viewer,
		})
		socket.refreshing.Unlock()
		if subscribed {
			socket.subs[sub] = &liveSub{}
		}
		return
	}
	if held != nil {
		s.endLive(socket, sub, held)
	}
	if s.refreshSight(socket.ctx, socket, nil) != nil {
		return
	}
	// The socket's context carries the viewer the upgrade resolved (withViewer), and a
	// subscription reads under the one the socket holds now (liveStreamer.Viewing); a socket that
	// holds none is a bug, refused rather than read as the owner.
	if err := store.RequireViewer(socket.ctx); err != nil {
		slog.Error("dispatch: live socket holds no viewer to start a subscription under", "error", err)
		socket.Send(liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not start"))
		return
	}
	ctx, err := store.ForConcurrentRead(socket.ctx)
	if err != nil {
		// The read loop holds no pooled connection, so this is a bug, not the page's frame.
		slog.Error("dispatch: live socket could not mark a subscription's context for the pool", "error", err)
		socket.Send(liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not start"))
		return
	}
	stream := &liveSubscriptionStream{server: s, socket: socket}
	running, refusal := other.start(ctx, stream, sub, frame.View, eventsResume)
	if refusal != nil {
		refusal.Sub = sub
		socket.Send(*refusal)
		return
	}
	if running == nil {
		// A kind must start the subscription or refuse it; one that did neither is a bug, and the
		// socket holds nothing it could never stop.
		slog.Error("dispatch: a live view kind neither started nor refused a subscription", "kind", kind)
		socket.Send(liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not start"))
		return
	}
	socket.subs[sub] = &liveSub{streamed: &streamedLiveSub{running: running, stream: stream}}
}

// unsubscribeLive ends the subscription sub names, of any kind; a sub the socket does not hold is
// no error.
func (s *server) unsubscribeLive(socket *liveSocket, sub string) {
	if held := socket.subs[sub]; held != nil {
		s.endLive(socket, sub, held)
	}
}

// endLive ends the subscription the socket holds under sub. The hub drops a delivery view's. An
// events or agent subscription stops beside the read loop, which does not wait for it: its frames
// still queued are no longer written, and the socket joins the stop when it ends.
func (s *server) endLive(socket *liveSocket, sub string, held *liveSub) {
	delete(socket.subs, sub)
	if held.streamed == nil {
		s.deliveryHub.Unsubscribe(socket, sub)
		return
	}
	held.streamed.stream.stopped.Store(true)
	socket.ending.Add(1)
	go func() {
		defer socket.ending.Done()
		held.streamed.running.stop()
	}()
}

// endLiveSubscriptions stops every events and agent subscription the socket holds, once it has
// ended, and waits for each, including any stopped earlier. At shutdown only, an agent view
// still in its NATS call can outlive this wait (natsExitWait). The hub drops the
// delivery views' subscriptions (deliveryHub.Close).
func (s *server) endLiveSubscriptions(socket *liveSocket) {
	for sub, held := range socket.subs {
		if held.streamed != nil {
			s.endLive(socket, sub, held)
		}
	}
	socket.ending.Wait()
}

// hasLiveResume reports whether a subscribe frame carried a resume: JSON null is none.
func hasLiveResume(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

// decodeLiveResume decodes a subscribe frame's resume as T; it is nil when the frame carried
// none. A member T does not declare is refused by name, where a member of the frame around it is
// ignored (decodeSocketClientFrame): a resume is the point the view restarts from, so one of
// another kind's shape, or one carrying a member this build drops, would start the view somewhere
// other than where the page left it - rows it never sees, or sees twice - which is a loss the
// page is told about rather than served.
func decodeLiveResume[T any](raw json.RawMessage) (*T, error) {
	if !hasLiveResume(raw) {
		return nil, nil
	}
	var resume T
	if err := decodeSocketClientFrame(raw, &resume); err != nil {
		return nil, err
	}
	if undeclared := undeclaredMembers(&resume, raw); len(undeclared) > 0 {
		return nil, errors.New("this view's resume does not take " + strings.Join(undeclared, ", "))
	}
	return &resume, nil
}
