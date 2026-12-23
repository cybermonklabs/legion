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
	"github.com/sjawhar/envoy/poolguard"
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
// refused TOO_MANY_SUBSCRIPTIONS and starts nothing. A subscribe for a sub the socket holds
// replaces it, whatever its kind. Every subscription ends when the socket does.

// errLiveSocketClosed is what SendWait answers once the socket has ended.
var errLiveSocketClosed = errors.New("dispatch: the live socket closed")

// liveSubscription is one events or agent subscription, running on a goroutine of its own. stop
// ends it: it cancels the subscription's context and returns once the goroutine has returned,
// unless the server has reached its exit deadline and the subscription is an agent view. The
// socket calls stop once, beside its read loop when the page unsubscribes or replaces the sub, or
// as the socket ends; the subscription may already have ended on its own.
type liveSubscription interface{ stop() }

// liveStreamer is what an events or agent subscription writes through.
type liveStreamer interface {
	// SendWait queues frame on the stream queue, waiting for room; it returns errLiveSocketClosed
	// once the socket has ended, which ends ctx too, and otherwise ctx's error once ctx (the
	// subscription's own) ends.
	SendWait(ctx context.Context, frame any) error
	// Holds reports whether the caller's credential holds one OAuth scope, as the socket kept
	// that credential at the upgrade: the gate a view only a person's credential may watch uses,
	// since gateRouteScopes gates a route and no frame carries a credential.
	Holds(scope string) bool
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
	// carries a pool mark of the subscription's own (poolguard.ForConcurrentRead), so it may read the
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
// has stopped: none of them follows what replaced it.
type liveSubscriptionStream struct {
	socket  *liveSocket
	stopped atomic.Bool
	// Only the writer touches progress. An eventCursorBarrier reads it in queue order.
	progress eventWriteProgress
}

// liveStreamFrame is one frame on a socket's stream queue, with the subscription that queued it.
type liveStreamFrame struct {
	from  *liveSubscriptionStream
	frame any
}

type eventWriteProgress struct {
	written int64
	dropped []LiveEventFrame
}

// eventCursorBarrier takes the writer's cursor and the frames it discarded
// before the barrier, after any write already in flight finishes.
type eventCursorBarrier chan eventWriteProgress

func flushEventWrites(ctx context.Context, stream liveStreamer) (eventWriteProgress, bool) {
	reply := make(eventCursorBarrier, 1)
	if stream.SendWait(ctx, reply) != nil {
		return eventWriteProgress{}, false
	}
	select {
	case progress := <-reply:
		return progress, true
	case <-ctx.Done():
		return eventWriteProgress{}, false
	}
}

func (stream *liveSubscriptionStream) SendWait(ctx context.Context, frame any) error {
	if err := stream.ended(ctx); err != nil {
		return err
	}
	select {
	case stream.socket.stream <- liveStreamFrame{from: stream, frame: frame}:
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

func (stream *liveSubscriptionStream) Holds(scope string) bool { return stream.socket.holds(scope) }

// subscribeLive answers one subscribe frame: it starts the subscription the frame's view's kind
// names in place of any the socket holds under the frame's sub, or answers the error frame refusing
// it. A frame the socket refuses itself (no sub, a kind it does not serve, a resume of another
// kind's shape, a sub past the cap) changes nothing. Otherwise the subscription the sub held ends
// first, so a refusal from the hub or the kind leaves the sub holding nothing; but a delivery view
// in a delivery view's place is the hub's to replace, and the hub keeps the earlier one when it
// refuses the new, as it always has.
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
		ctx := poolguard.WithTransactionTracking(socket.ctx)
		var caller model.Actor
		var readerEpoch <-chan struct{}
		var err error
		if kind == legionBoardView {
			// The board's admission reads the current grants independently of cached views.
			readerEpoch = s.socketAccess.Epoch()
			caller = socket.caller
			var viewer model.Viewer
			viewer, err = s.viewerOf(ctx, caller)
			caller.Viewer = &viewer
		} else {
			caller, readerEpoch, err = s.liveSocketReader(ctx, socket)
		}
		if err != nil {
			slog.Error("dispatch: live socket could not read the projects its caller sees", "error", err)
			socket.Send(liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not read the projects its caller sees"))
			return
		}
		subscription := deliverySubscription{Sub: sub, View: frame.View.DeliveryLiveView, Resume: deliveryResume, Caller: caller, readerEpoch: readerEpoch}
		if kind == legionBoardView {
			subscription.Visible = caller.Viewer.Sees
		}
		if s.deliveryHub.Subscribe(socket, subscription) {
			socket.subs[sub] = &liveSub{}
		}
		return
	}
	if held != nil {
		s.endLive(socket, sub, held)
	}
	ctx, err := poolguard.ForConcurrentRead(socket.ctx)
	if err != nil {
		// The read loop holds no pooled connection, so this is a bug, not the page's frame.
		slog.Error("dispatch: live socket could not mark a subscription's context for the pool", "error", err)
		socket.Send(liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not start"))
		return
	}
	stream := &liveSubscriptionStream{socket: socket}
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
