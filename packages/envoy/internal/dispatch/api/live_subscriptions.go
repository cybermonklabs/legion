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
// page's own and dispatches on its view's kind: a delivery view (timeline, legion, legion_issue)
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

type liveSubscription interface{ stop() }

type liveStreamer interface {
	SendWait(ctx context.Context, frame any) error
	Holds(scope string) bool
}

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
		select {
		case <-running.done:
		default:
			running.agentExit.abandonedSubscriptions.Add(1)
		}
	}
}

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

type liveKind struct {
	resumes bool
	start   func(ctx context.Context, stream liveStreamer, sub string, view LiveView, resume *EventsLiveResume) (liveSubscription, *LiveError)
}

type liveSub struct {
	streamed *streamedLiveSub
}

type streamedLiveSub struct {
	running liveSubscription
	stream  *liveSubscriptionStream
}

type liveSubscriptionStream struct {
	socket   *liveSocket
	stopped  atomic.Bool
	progress eventWriteProgress
}

type liveStreamFrame struct {
	from  *liveSubscriptionStream
	frame any
}

type eventWriteProgress struct {
	written int64
	dropped []queuedLiveEvent
}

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

func (stream *liveSubscriptionStream) ended(ctx context.Context) error {
	select {
	case <-stream.socket.closed:
		return errLiveSocketClosed
	default:
		return ctx.Err()
	}
}

func (stream *liveSubscriptionStream) Holds(scope string) bool { return stream.socket.holds(scope) }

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
		slog.Error("dispatch: a live view kind neither started nor refused a subscription", "kind", kind)
		socket.Send(liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not start"))
		return
	}
	socket.subs[sub] = &liveSub{streamed: &streamedLiveSub{running: running, stream: stream}}
}

func (s *server) unsubscribeLive(socket *liveSocket, sub string) {
	if held := socket.subs[sub]; held != nil {
		s.endLive(socket, sub, held)
	}
}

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

func (s *server) endLiveSubscriptions(socket *liveSocket) {
	for sub, held := range socket.subs {
		if held.streamed != nil {
			s.endLive(socket, sub, held)
		}
	}
	socket.ending.Wait()
}

func hasLiveResume(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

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
