package access

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	liveSocketStream    = 64
	liveSocketReadLimit = 8 << 20

	liveSocketReadBuffer = 4096

	liveSocketBuildRetiredReason = "build retired"
)

func newLiveSocket(ctx context.Context, conn *gws.Conn, credential *model.Credential, deadlines clock.Clock) *core.LiveSocket {
	ctx, cancel := context.WithCancel(ctx)
	socket := &core.LiveSocket{
		Conn:       conn,
		Ctx:        accesslog.EndsWithItsClient(ctx),
		Cancel:     cancel,
		Credential: credential,
		Reading:    make(chan struct{}, 1),
		Queue:      make(chan any, core.LiveSocketQueue),
		Stream:     make(chan core.LiveStreamFrame, liveSocketStream),
		Full:       make(chan struct{}),
		Closed:     make(chan struct{}),
		Subs:       map[string]*core.LiveSub{},
		Clock:      cmp.Or[clock.Clock](deadlines, clock.Real()),
	}
	socket.Shut.Open()
	return socket
}

type LiveSocketReadKey struct{}

func (s *Server) LiveSocketViewerOf(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	epoch := s.SocketAccess.Epoch()
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err == nil && resolved {
		r = r.WithContext(context.WithValue(r.Context(), LiveSocketReadKey{}, core.LiveSocketRead{Epoch: epoch, Viewer: &viewer}))
	}
	return r, viewer, resolved, err
}

func (s *Server) liveSocketReader(ctx context.Context, socket *core.LiveSocket, renew bool) (model.Actor, <-chan struct{}, error) {
	select {
	case socket.Reading <- struct{}{}:
		defer func() { <-socket.Reading }()
	case <-ctx.Done():
		return model.Actor{}, nil, ctx.Err()
	}
	if renew {
		socket.Read = core.LiveSocketRead{}
	}
	epoch := s.SocketAccess.Epoch()
	caller := socket.Caller
	if socket.Read.Epoch != epoch {
		viewer, err := s.ViewerOf(ctx, caller)
		if err != nil {
			return model.Actor{}, nil, err
		}
		socket.Read = core.LiveSocketRead{Epoch: epoch, Viewer: &viewer}
	}
	caller.Viewer = socket.Read.Viewer
	return caller, epoch, nil
}

func (s *Server) socketViewContext(ctx context.Context, stream core.LiveStreamer) (context.Context, <-chan struct{}, error) {
	return s.readSocketView(ctx, stream, false)
}

func (s *Server) renewedSocketView(ctx context.Context, stream core.LiveStreamer) (context.Context, <-chan struct{}, error) {
	return s.readSocketView(ctx, stream, true)
}

func (s *Server) readSocketView(ctx context.Context, stream core.LiveStreamer, renew bool) (context.Context, <-chan struct{}, error) {
	socketStream, ok := stream.(*core.LiveSubscriptionStream)
	if !ok {
		return ctx, nil, nil
	}
	reader, epoch, err := s.liveSocketReader(ctx, socketStream.Socket, renew)
	if err != nil {
		return ctx, nil, err
	}
	return model.WithSocketReader(ctx, reader), epoch, nil
}

func WithSocketRequestReader(ctx context.Context, reader model.Actor) context.Context {
	if lazy, ok := ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer); ok && lazy.Read.Load() && lazy.Err == nil {
		reader.Viewer = &lazy.Viewer
	}
	return model.WithSocketReader(ctx, reader)
}

func (s *Server) LiveSocketAge() time.Duration {
	if s.Deps.LiveSocketAge != nil {
		return s.Deps.LiveSocketAge()
	}
	return randomLiveSocketAge()
}

func randomLiveSocketAge() time.Duration {
	return contracts.LiveSocketMinAge + rand.N(contracts.LiveSocketMaxAge-contracts.LiveSocketMinAge)
}

func (s *Server) ServeLiveSocket(w http.ResponseWriter, r *http.Request) {
	actor, signedIn, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	build := r.URL.Query().Get(contracts.LiveSocketWebBuildParam)
	if signedIn && build == "" {
		core.WriteError(w, r, apicode.WebBuildRequired, "a signed-in page must name its build in web_build")
		return
	}
	live, retired, err := (&platform.Server{Server: s.Server}).RetiredBuild(r.Context(), build)
	if s.RefusedBySocketCheck(w, r) {
		return
	}
	if err != nil {
		s.Log().Warn("dispatch: live socket: could not read whether its page's build is retired", "error", err)
	}
	upgrader := gws.Upgrader{EnableCompression: true, ReadBufferSize: liveSocketReadBuffer, HandshakeTimeout: docs.UpgradeWriteWait}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.UpgradedLiveSockets.Add(1)
	defer s.UpgradedLiveSockets.Add(-1)
	aged := s.Clock().NewTimer(s.LiveSocketAge())
	defer aged.Stop()
	socket := newLiveSocket(r.Context(), conn, actor.Credential, s.Deps.LiveSocketClock)
	socket.Caller = actor
	socket.Read, _ = r.Context().Value(LiveSocketReadKey{}).(core.LiveSocketRead)
	socket.Hooks = s.LiveSocketHooks
	socket.RelayClock, socket.RelayLatency = s.Clock(), s.AgentFrameRelayLatency
	if retired {
		s.Log().Info("dispatch: live socket closed: its page's build is retired", "live_entry", live, "web_build", accesslog.ClipShown(build))
		socket.CloseUnserved(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
		return
	}
	if !s.LiveSockets.Add(socket) {
		socket.CloseUnserved(gws.CloseServiceRestart, "")
		return
	}
	defer s.LiveSockets.Remove(socket)
	defer conn.Close()
	defer socket.StopReadDeadline()
	defer s.DeliveryHub.Close(socket)
	defer s.endLiveSubscriptions(socket)

	pongWait := 2 * core.DefaultStreamHeartbeat
	conn.SetReadLimit(liveSocketReadLimit)
	socket.AwaitPong(pongWait)
	pings := cmp.Or[clock.Clock](s.Deps.LiveSocketPingClock, clock.Real())
	conn.SetPongHandler(func(payload string) error {
		socket.ReceivePong(payload, pings.Now(), pongWait)
		return nil
	})
	readerDone := make(chan struct{})
	var writer duty.Work
	writer.Go(func() {
		defer socket.Ended()
		socket.Write(r.Context(), s.Lifetime.Done(), pings, aged.C(), readerDone)
	})

	var readErr error
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			readErr = err
			break
		}
		if kind != gws.TextMessage {
			socket.Send(core.LiveRefusal("", apicode.InvalidFrame, "a frame is one JSON object in a text message"))
			continue
		}
		s.liveSocketFrame(socket, data)
	}
	close(readerDone)
	writer.Wait()
	if errors.Is(readErr, gws.ErrReadLimit) {
		socket.EndReads(core.LiveSocketCloseWait)
		_, _ = io.Copy(io.Discard, conn.NetConn())
	}
}

func (s *Server) liveSocketFrame(socket *core.LiveSocket, data []byte) {
	var head struct {
		Type string `json:"type"`
		Sub  string `json:"sub"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		socket.Send(core.LiveRefusal("", apicode.InvalidFrame, "a frame is one JSON object with a string type and sub: "+core.JSONFaultText(err)))
		return
	}
	sub := head.Sub
	if refusal := core.UnstorableJSON("", data); refusal != nil {
		if !text.Storable(sub) {
			sub = ""
		}
		socket.Send(core.LiveRefusal(sub, refusal.Code, refusal.Message))
		return
	}
	if (head.Type == "subscribe" || head.Type == "unsubscribe") && socket.Ctx.Err() != nil {
		return
	}
	switch head.Type {
	case "subscribe":
		var frame LiveSubscribe
		if err := decodeSocketClientFrame(data, &frame); err != nil {
			socket.Send(core.LiveRefusal(sub, apicode.InvalidFrame, "a subscribe frame: "+core.JSONFaultText(err)))
			return
		}
		if frame.View.Query != nil {
			if refusal := UnstorableQuery(*frame.View.Query); refusal != nil {
				socket.Send(core.LiveRefusal(sub, refusal.Code, refusal.Message))
				return
			}
		}
		s.subscribeLive(socket, frame)
	case "unsubscribe":
		var frame LiveUnsubscribe
		if err := decodeSocketClientFrame(data, &frame); err != nil {
			socket.Send(core.LiveRefusal(sub, apicode.InvalidFrame, "an unsubscribe frame: "+core.JSONFaultText(err)))
			return
		}
		if frame.Sub == "" {
			socket.Send(core.LiveRefusal("", apicode.InvalidFrame, "an unsubscribe frame names its sub"))
			return
		}
		s.unsubscribeLive(socket, frame.Sub)
	default:
		socket.Send(core.LiveRefusal(sub, apicode.InvalidFrame, "type must be subscribe or unsubscribe"))
	}
}

func decodeSocketClientFrame(data []byte, frame any) error {
	return json.Unmarshal(data, frame)
}
