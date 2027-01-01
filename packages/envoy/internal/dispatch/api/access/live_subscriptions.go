package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type RunningSubscription struct {
	cancel    context.CancelFunc
	done      chan struct{}
	agentExit *core.NatsExitWait
}

func (running *RunningSubscription) Stop() {
	running.cancel()
	if running.agentExit == nil {
		<-running.done
		return
	}
	select {
	case <-running.done:
	case <-running.agentExit.Ctx.Done():
	}
}

func (s *Server) RunSubscription(ctx context.Context, counted *duty.Work, life func(ctx context.Context)) *RunningSubscription {
	ctx, cancel := context.WithCancel(ctx)
	running := &RunningSubscription{cancel: cancel, done: make(chan struct{})}
	if !counted.Go(func() {
		defer close(running.done)
		defer cancel()
		life(ctx)
	}) {
		cancel()
		close(running.done)
	}
	return running
}

func flushEventWrites(ctx context.Context, stream core.LiveStreamer) (core.EventWriteProgress, bool) {
	reply := make(core.EventCursorBarrier, 1)
	if stream.SendWait(ctx, reply) != nil {
		return core.EventWriteProgress{}, false
	}
	select {
	case progress := <-reply:
		return progress, true
	case <-ctx.Done():
		return core.EventWriteProgress{}, false
	}
}

func (s *Server) subscribeLive(socket *core.LiveSocket, frame LiveSubscribe) {
	sub := frame.Sub
	if sub == "" {
		socket.Send(core.LiveRefusal("", apicode.InvalidFrame, "a subscribe frame names its sub"))
		return
	}
	kind := frame.View.Kind
	_, delivery := core.DeliveryLiveKinds[kind]
	other, served := s.LiveKinds[kind]
	if !delivery && !served {
		socket.Send(core.LiveRefusal(sub, apicode.InvalidFrame, "view.kind "+strconv.Quote(kind)+" is not a view this socket serves"))
		return
	}
	var deliveryResume *core.DeliveryLiveResume
	var eventsResume *core.EventsLiveResume
	var err error
	switch {
	case delivery:
		if frame.View.SessionID != nil {
			socket.Send(core.LiveRefusal(sub, apicode.InvalidFrame, "a "+kind+" view names no session_id"))
			return
		}
		deliveryResume, err = decodeLiveResume[core.DeliveryLiveResume](frame.Resume)
	case other.Resumes:
		eventsResume, err = decodeLiveResume[core.EventsLiveResume](frame.Resume)
	case hasLiveResume(frame.Resume):
		err = errors.New("view.kind " + strconv.Quote(kind) + " takes no resume")
	}
	if err != nil {
		socket.Send(core.LiveRefusal(sub, apicode.InvalidFrame, "a subscribe frame's resume: "+core.JSONFaultText(err)))
		return
	}
	held := socket.Subs[sub]
	if held == nil && len(socket.Subs) >= contracts.LiveSocketMaxSubscriptions {
		socket.Send(core.LiveRefusal(sub, apicode.TooManySubscriptions, fmt.Sprintf(
			"a socket holds at most %d subscriptions; unsubscribe one before subscribing another", contracts.LiveSocketMaxSubscriptions)))
		return
	}

	if delivery {
		if held != nil && held.Streamed != nil {
			s.endLive(socket, sub, held)
		}
		ctx := poolguard.WithTransactionTracking(socket.Ctx)
		var caller model.Actor
		var readerEpoch <-chan struct{}
		var err error
		if core.LegionLiveView(kind) {
			readerEpoch = s.SocketAccess.Epoch()
			caller = socket.Caller
			var viewer model.Viewer
			viewer, err = s.ViewerOf(ctx, caller)
			caller.Viewer = &viewer
		} else {
			caller, readerEpoch, err = s.liveSocketReader(ctx, socket, false)
		}
		var missesProject bool
		if err == nil {
			missesProject, err = core.MissesProject(ctx, s.Deps.Store.Pool, *caller.Viewer)
		}
		if err != nil {
			if !store.EndedByClient(ctx, err) {
				slog.Error("dispatch: live socket could not read the projects its caller sees", apirefusal.LogFields(err)...)
			}
			socket.Send(core.LiveRefusal(sub, apicode.InternalError, "the subscription could not read the projects its caller sees"))
			return
		}
		subscription := core.DeliverySubscription{Sub: sub, View: frame.View.DeliveryLiveView, Resume: deliveryResume, Caller: caller, MissesProject: missesProject, ReaderEpoch: readerEpoch}
		if kind == core.LegionBoardView {
			subscription.Visible = caller.Viewer.Sees
		}
		if s.DeliveryHub.Subscribe(socket, subscription) {
			socket.Subs[sub] = &core.LiveSub{}
		}
		return
	}
	if held != nil {
		s.endLive(socket, sub, held)
	}
	ctx, err := poolguard.ForConcurrentRead(socket.Ctx)
	if err != nil {
		slog.Error("dispatch: live socket could not mark a subscription's context for the pool", apirefusal.LogFields(err)...)
		socket.Send(core.LiveRefusal(sub, apicode.InternalError, "the subscription could not start"))
		return
	}
	stream := &core.LiveSubscriptionStream{Socket: socket}
	running, refusal := other.Start(ctx, stream, sub, frame.View, eventsResume)
	if refusal != nil {
		refusal.Sub = sub
		socket.Send(*refusal)
		return
	}
	if running == nil {
		slog.Error("dispatch: a live view kind neither started nor refused a subscription", "kind", kind)
		socket.Send(core.LiveRefusal(sub, apicode.InternalError, "the subscription could not start"))
		return
	}
	socket.Subs[sub] = &core.LiveSub{Streamed: &core.StreamedLiveSub{Running: running, Stream: stream}}
}

func (s *Server) unsubscribeLive(socket *core.LiveSocket, sub string) {
	if held := socket.Subs[sub]; held != nil {
		s.endLive(socket, sub, held)
	}
}

func (s *Server) endLive(socket *core.LiveSocket, sub string, held *core.LiveSub) {
	delete(socket.Subs, sub)
	if held.Streamed == nil {
		s.DeliveryHub.Unsubscribe(socket, sub)
		return
	}
	held.Streamed.Stream.Stopped.Store(true)
	socket.Ending.Go(func() {
		held.Streamed.Running.Stop()
	})
}

func (s *Server) endLiveSubscriptions(socket *core.LiveSocket) {
	for sub, held := range socket.Subs {
		if held.Streamed != nil {
			s.endLive(socket, sub, held)
		}
	}
	socket.Ending.Wait()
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
	if undeclared := core.UndeclaredMembers(&resume, raw); len(undeclared) > 0 {
		return nil, errors.New("this view's resume does not take " + strings.Join(undeclared, ", "))
	}
	return &resume, nil
}
