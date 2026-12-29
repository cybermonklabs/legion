package api

import (
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	liveSocketQueue                   = 16
	liveSocketStream                  = 64
	liveSocketReadLimit               = 8 << 20
	liveSocketWriteWait               = 10 * time.Second
	liveSocketCloseWait               = time.Second
	liveSocketReadBuffer              = 4096
	liveSocketMaxAgeReason            = "max age"
	liveSocketCredentialExpiredReason = "credential expired"
	liveSocketBuildRetiredReason      = "build retired"
)

type liveSocket struct {
	conn         *gws.Conn
	ctx          context.Context
	cancel       context.CancelFunc
	credential   *model.Credential
	caller       model.Actor
	readMu       sync.Mutex
	read         liveSocketRead
	queue        chan any
	stream       chan liveStreamFrame
	full         chan struct{}
	fullOnce     sync.Once
	shut         chan struct{}
	shutOnce     sync.Once
	shutCode     int
	shutReason   string
	closed       chan struct{}
	deadline     sync.Mutex
	closing      bool
	clock        clock.Clock
	readsEnd     clock.Timer
	readsDue     time.Time
	pingTag      [8]byte
	pingSent     time.Time
	roundTrip    time.Duration
	relayClock   clock.Clock
	relayLatency *metrics.Histogram
	subs         map[string]*liveSub
	ending       sync.WaitGroup
	beforePick   func(socket *liveSocket, takesStream bool)

	nothingRestricted     func() bool
	deliveryDiscard       map[string]bool
	deliveryFreshnessSent *deliveryFreshnessVerdict
}

func newLiveSocket(ctx context.Context, conn *gws.Conn, credential *model.Credential, deadlines clock.Clock) *liveSocket {
	ctx, cancel := context.WithCancel(ctx)
	return &liveSocket{
		conn:       conn,
		ctx:        ctx,
		cancel:     cancel,
		credential: credential,
		queue:      make(chan any, liveSocketQueue),
		stream:     make(chan liveStreamFrame, liveSocketStream),
		full:       make(chan struct{}),
		shut:       make(chan struct{}),
		closed:     make(chan struct{}),
		subs:       map[string]*liveSub{},
		clock:      cmp.Or[clock.Clock](deadlines, clock.Real()),

		nothingRestricted: func() bool { return false },
	}
}

func (socket *liveSocket) holds(scope string) bool {
	return socket.credential.Holds(scope)
}

type liveSocketRead struct {
	epoch  <-chan struct{}
	viewer *model.Viewer
}

type liveSocketReadKey struct{}

func (s *server) liveSocketViewerOf(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	epoch := s.socketAccess.Epoch()
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err == nil && resolved {
		r = r.WithContext(context.WithValue(r.Context(), liveSocketReadKey{}, liveSocketRead{epoch, &viewer}))
	}
	return r, viewer, resolved, err
}

// liveSocketReader answers the viewer that socket has where it cannot be read again while nothing is restricted. It
// answers the present epoch with it, since a caller that waits for the end of an ended one would spin. viewerReadIn
// tells such a viewer from one read in that epoch.
func (s *server) liveSocketReader(ctx context.Context, socket *liveSocket) (model.Actor, <-chan struct{}, error) {
	ctx, cancel := s.socketReadContext(ctx)
	defer cancel()
	caller := socket.caller
	for {
		epoch := s.socketAccess.Epoch()
		socket.readMu.Lock()
		read := socket.read
		socket.readMu.Unlock()
		caller.Viewer = read.viewer
		if read.epoch == epoch && read.viewer != nil {
			return caller, epoch, nil
		}
		viewer, kept, err := s.socketViewer(ctx, caller, epoch)
		if err != nil {
			return model.Actor{}, nil, err
		}
		if epochEnded(epoch) {
			if ctx.Err() != nil && !s.nothingRestricted() {
				return model.Actor{}, nil, ctx.Err()
			}
			continue
		}
		if !kept {
			socket.readMu.Lock()
			socket.read = liveSocketRead{epoch, &viewer}
			socket.readMu.Unlock()
		}
		caller.Viewer = &viewer
		return caller, epoch, nil
	}
}

func (socket *liveSocket) viewerReadIn(epoch <-chan struct{}) bool {
	socket.readMu.Lock()
	defer socket.readMu.Unlock()
	return socket.read.epoch == epoch
}

func (s *server) socketViewContext(ctx context.Context, stream liveStreamer) (context.Context, <-chan struct{}, error) {
	socketStream, ok := stream.(*liveSubscriptionStream)
	if !ok {
		return ctx, nil, nil
	}
	reader, epoch, err := s.liveSocketReader(ctx, socketStream.socket)
	if err != nil {
		return ctx, nil, err
	}
	return socketReaderContext(ctx, reader), epoch, nil
}

func withSocketRequestReader(ctx context.Context, reader model.Actor) context.Context {
	if lazy, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok && lazy.read.Load() && lazy.err == nil {
		reader.Viewer = &lazy.viewer
	}
	return model.WithSocketReader(ctx, reader)
}

func (s *server) liveSocketAge() time.Duration {
	if s.deps.LiveSocketAge != nil {
		return s.deps.LiveSocketAge()
	}
	return randomLiveSocketAge()
}

func randomLiveSocketAge() time.Duration {
	return contracts.LiveSocketMinAge + rand.N(contracts.LiveSocketMaxAge-contracts.LiveSocketMinAge)
}

func (socket *liveSocket) Send(frame any) bool {
	select {
	case socket.queue <- frame:
		return true
	default:
		socket.fullOnce.Do(func() { close(socket.full) })
		return false
	}
}

func (socket *liveSocket) overflowed() bool {
	select {
	case <-socket.full:
		return true
	default:
		return false
	}
}

func (socket *liveSocket) ended() {
	close(socket.closed)
	socket.cancel()
}

func (socket *liveSocket) shutWith(code int, reason string) {
	socket.shutOnce.Do(func() {
		socket.shutCode, socket.shutReason = code, reason
		close(socket.shut)
	})
}

func (socket *liveSocket) awaitPong(wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if !socket.closing {
		socket.endReadsInLocked(wait)
	}
}

func (socket *liveSocket) ping(pings clock.Clock) (LiveHeartbeat, error) {
	var tag [8]byte
	_, _ = cryptorand.Read(tag[:])
	socket.deadline.Lock()
	socket.pingTag, socket.pingSent = tag, pings.Now()
	beat := liveHeartbeat
	beat.RoundTripMS = float64(socket.roundTrip) / float64(time.Millisecond)
	socket.deadline.Unlock()
	return beat, socket.conn.WriteControl(gws.PingMessage, tag[:], time.Now().Add(liveSocketWriteWait))
}

func (socket *liveSocket) receivePong(payload string, at time.Time, wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if socket.closing {
		return
	}
	if !socket.pingSent.IsZero() && payload == string(socket.pingTag[:]) {
		if elapsed := at.Sub(socket.pingSent); elapsed > 0 {
			socket.roundTrip = elapsed
		}
		socket.pingSent = time.Time{}
	}
	socket.endReadsInLocked(wait)
}

func (socket *liveSocket) endReads(wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	socket.closing = true
	socket.endReadsInLocked(wait)
}

func (socket *liveSocket) endReadsInLocked(wait time.Duration) {
	if wait <= 0 {
		socket.readsDue = time.Time{}
		if socket.readsEnd != nil {
			socket.readsEnd.Stop()
		}
		socket.endReadsNow()
		return
	}
	_ = socket.conn.SetReadDeadline(time.Time{})
	socket.readsDue = socket.clock.Now().Add(wait)
	if socket.readsEnd == nil {
		socket.readsEnd = socket.clock.AfterFunc(wait, socket.endReadsIfDue)
		return
	}
	socket.readsEnd.Reset(wait)
}

func (socket *liveSocket) endReadsIfDue() {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if !socket.readsDue.IsZero() && !socket.clock.Now().Before(socket.readsDue) {
		socket.endReadsNow()
	}
}

func (socket *liveSocket) endReadsNow() {
	_ = socket.conn.SetReadDeadline(time.Now())
}

func (socket *liveSocket) stopReadDeadline() {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	socket.readsDue = time.Time{}
	if socket.readsEnd != nil {
		socket.readsEnd.Stop()
	}
}

func (socket *liveSocket) close(code int, reason string) {
	err := socket.conn.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(code, reason), time.Now().Add(liveSocketWriteWait))
	if err != nil {
		socket.endReads(0)
		return
	}
	socket.endReads(liveSocketCloseWait)
}

func (socket *liveSocket) closeUnserved(code int, reason string) {
	defer socket.cancel()
	defer socket.conn.Close()
	defer socket.stopReadDeadline()
	socket.close(code, reason)
	for {
		if _, _, err := socket.conn.NextReader(); err != nil {
			return
		}
	}
}

func (socket *liveSocket) write(ctx context.Context, lifetime <-chan struct{}, pings clock.Clock, aged <-chan time.Time, readerDone <-chan struct{}) {
	ticker := clock.NewTicker(pings, defaultStreamHeartbeat, false)
	defer ticker.Stop()
	var taken liveStreamFrame
	for {
		if socket.overflowed() {
			slog.Info("dispatch: live socket closed: its page fell behind", "queued", liveSocketQueue)
			socket.close(gws.CloseTryAgainLater, "")
			return
		}
		if taken.from != nil && len(socket.queue) == 0 {
			queued := taken
			taken = liveStreamFrame{}
			if !socket.writeStreamFrame(ctx, queued) {
				return
			}
			continue
		}
		stream := socket.stream
		if len(socket.queue) > 0 || taken.from != nil {
			stream = nil
		}
		if socket.beforePick != nil {
			socket.beforePick(socket, stream != nil)
		}
		var frame any
		select {
		case <-readerDone:
			return
		case <-socket.full:
			continue
		case <-socket.shut:
			socket.close(socket.shutCode, socket.shutReason)
			return
		case <-aged:
			socket.close(contracts.LiveSocketMaxAgeClose, liveSocketMaxAgeReason)
			return
		case <-lifetime:
			socket.close(gws.CloseServiceRestart, "")
			return
		case <-ctx.Done():
			socket.closeForCaller(ctx)
			return
		case <-ticker.C():
			ticker.Took()
			if ctx.Err() != nil {
				socket.closeForCaller(ctx)
				return
			}
			beat, err := socket.ping(pings)
			if err != nil {
				socket.endReads(0)
				return
			}
			if !socket.writeFrame(ctx, beat) {
				return
			}
			ticker.Next()
			continue
		case frame = <-socket.queue:
		case queued := <-stream:
			if len(socket.queue) > 0 {
				taken = queued
				continue
			}
			if !socket.writeStreamFrame(ctx, queued) {
				return
			}
			continue
		}
		if !socket.writeFrame(ctx, frame) {
			return
		}
	}
}

func (socket *liveSocket) writeStreamFrame(ctx context.Context, queued liveStreamFrame) bool {
	if queued.from.stopped.Load() {
		return true
	}
	switch frame := queued.frame.(type) {
	case eventCursorBarrier:
		frame <- queued.from.progress
		queued.from.progress.dropped = nil
		return true
	case queuedLiveEvent:
		dropped := &queued.from.progress.dropped
		// An event behind a dropped one is dropped too, since the reread sends them after what was written.
		if epochEnded(frame.epoch) && (len(*dropped) > 0 || !socket.nothingRestricted()) {
			*dropped = append(*dropped, frame)
			return true
		}
		if !socket.writeFrame(ctx, frame.wire) {
			return false
		}
		queued.from.progress.written = frame.position
		return true
	case queuedAgentFrame:
		return socket.writeAgentFrame(ctx, queued.from, frame)
	default:
		return socket.writeFrame(ctx, queued.frame)
	}
}

func (socket *liveSocket) closeForCaller(ctx context.Context) {
	if errors.Is(context.Cause(ctx), errCredentialExpired) {
		socket.close(contracts.LiveSocketMaxAgeClose, liveSocketCredentialExpiredReason)
	} else {
		socket.close(gws.ClosePolicyViolation, "")
	}
}

// closeUnread ends a socket whose access could not be read, so that its page connects again. A socket that its caller's
// credential has ended meanwhile closes for that.
func (socket *liveSocket) closeUnread(ctx context.Context) {
	if ctx.Err() != nil {
		socket.closeForCaller(ctx)
		return
	}
	socket.close(gws.CloseTryAgainLater, "")
}

func (socket *liveSocket) writeFrame(ctx context.Context, frame any) bool {
	if queued, ok := frame.(queuedDeliveryFrame); ok {
		return socket.writeDeliveryFrame(ctx, queued)
	}
	if ctx.Err() != nil {
		socket.closeForCaller(ctx)
		return false
	}
	var relayMillis int64
	var measured bool
	if agent, ok := frame.(LiveAgentFrame); ok && agent.timing.closing != 0 {
		agent.Data, relayMillis, measured = agent.timing.relay(agent.Data, socket.relayClock.Now())
		frame = agent
	}
	data, err := json.Marshal(frame)
	if err != nil {
		slog.Error("dispatch: live socket closed: a frame did not encode", "frame", fmt.Sprintf("%T", frame), "error", err)
		socket.close(gws.CloseInternalServerErr, "")
		return false
	}
	_ = socket.conn.SetWriteDeadline(time.Now().Add(liveSocketWriteWait))
	if err := socket.conn.WriteMessage(gws.TextMessage, data); err != nil {
		socket.endReads(0)
		return false
	}
	if measured && socket.relayLatency != nil {
		socket.relayLatency.Observe(float64(relayMillis) / 1000)
	}
	return true
}

func (s *server) serveLiveSocket(w http.ResponseWriter, r *http.Request) {
	actor, signedIn, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	build := r.URL.Query().Get(contracts.LiveSocketWebBuildParam)
	if signedIn && build == "" {
		writeError(w, r, apicode.WebBuildRequired, "a signed-in page must name its build in web_build")
		return
	}
	live, retired, err := s.retiredBuild(r.Context(), build)
	if ended := socketCheckEndOf(r); ended != nil {
		s.writeAuthenticationError(w, r, socketCheckRefusal(ended))
		return
	}
	if err != nil {
		s.log().Warn("dispatch: live socket: could not read whether its page's build is retired", "error", err)
	}
	upgrader := gws.Upgrader{EnableCompression: true, ReadBufferSize: liveSocketReadBuffer}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	aged := s.clock().NewTimer(s.liveSocketAge())
	defer aged.Stop()
	socket := newLiveSocket(r.Context(), conn, actor.Credential, s.deps.LiveSocketClock)
	socket.caller = actor
	socket.read, _ = r.Context().Value(liveSocketReadKey{}).(liveSocketRead)
	socket.beforePick = s.liveWriterBeforePick
	socket.relayClock, socket.relayLatency = s.clock(), s.agentFrameRelayLatency
	socket.nothingRestricted = s.nothingRestricted
	if retired {
		s.log().Info("dispatch: live socket closed: its page's build is retired", "live_entry", live, "web_build", accesslog.Clip(build))
		socket.closeUnserved(contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
		return
	}
	if !s.liveSockets.add(socket) {
		socket.closeUnserved(gws.CloseServiceRestart, "")
		return
	}
	defer s.liveSockets.remove(socket)
	defer conn.Close()
	defer socket.stopReadDeadline()
	defer s.deliveryHub.Close(socket)
	defer s.endLiveSubscriptions(socket)

	pongWait := 2 * defaultStreamHeartbeat
	conn.SetReadLimit(liveSocketReadLimit)
	socket.awaitPong(pongWait)
	pings := cmp.Or[clock.Clock](s.deps.LiveSocketPingClock, clock.Real())
	conn.SetPongHandler(func(payload string) error {
		socket.receivePong(payload, pings.Now(), pongWait)
		return nil
	})
	readerDone := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer socket.ended()
		socket.write(r.Context(), s.lifetime.Done(), pings, aged.C(), readerDone)
	}()

	var readErr error
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			readErr = err
			break
		}
		if kind != gws.TextMessage {
			socket.Send(liveRefusal("", "INVALID_FRAME", "a frame is one JSON object in a text message"))
			continue
		}
		s.liveSocketFrame(socket, data)
	}
	close(readerDone)
	<-writerDone
	if errors.Is(readErr, gws.ErrReadLimit) {
		socket.endReads(liveSocketCloseWait)
		_, _ = io.Copy(io.Discard, conn.NetConn())
	}
}

func (s *server) liveSocketFrame(socket *liveSocket, data []byte) {
	var head struct {
		Type string `json:"type"`
		Sub  string `json:"sub"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		socket.Send(liveRefusal("", "INVALID_FRAME", "a frame is one JSON object with a string type and sub: "+err.Error()))
		return
	}
	sub := head.Sub
	if refusal := unstorableJSON("", data); refusal != nil {
		if !text.Storable(sub) {
			sub = ""
		}
		socket.Send(liveRefusal(sub, refusal.code.V1Name(), refusal.message))
		return
	}
	if (head.Type == "subscribe" || head.Type == "unsubscribe") && socket.ctx.Err() != nil {
		return
	}
	switch head.Type {
	case "subscribe":
		var frame LiveSubscribe
		if err := decodeSocketClientFrame(data, &frame); err != nil {
			socket.Send(liveRefusal(sub, "INVALID_FRAME", "a subscribe frame: "+err.Error()))
			return
		}
		if frame.View.Query != nil {
			if refusal := unstorableQuery(*frame.View.Query); refusal != nil {
				socket.Send(liveRefusal(sub, refusal.code.V1Name(), refusal.message))
				return
			}
		}
		s.subscribeLive(socket, frame)
	case "unsubscribe":
		var frame LiveUnsubscribe
		if err := decodeSocketClientFrame(data, &frame); err != nil {
			socket.Send(liveRefusal(sub, "INVALID_FRAME", "an unsubscribe frame: "+err.Error()))
			return
		}
		if frame.Sub == "" {
			socket.Send(liveRefusal("", "INVALID_FRAME", "an unsubscribe frame names its sub"))
			return
		}
		s.unsubscribeLive(socket, frame.Sub)
	default:
		socket.Send(liveRefusal(sub, "INVALID_FRAME", "type must be subscribe or unsubscribe"))
	}
}

func decodeSocketClientFrame(data []byte, frame any) error {
	return json.Unmarshal(data, frame)
}

func (s *server) disconnectLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookDisconnectSockets)
}

func (s *server) rotateLiveSockets(w http.ResponseWriter, r *http.Request) {
	s.shutLiveSockets(w, r, hookRotateSockets)
}

func (s *server) shutLiveSockets(w http.ResponseWriter, r *http.Request, hook string) {
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hook})
}

func (s *server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.liveSockets.all() {
		socket.shutWith(code, reason)
	}
}

type liveSocketSet struct {
	mu           sync.Mutex
	open         map[*liveSocket]struct{}
	serving      duty.Work
	viewers      socketReads[model.Viewer]
	everyProject socketReads[bool]

	viewerReadFailed atomic.Pointer[time.Time]
}

func (set *liveSocketSet) add(socket *liveSocket) bool {
	set.mu.Lock()
	defer set.mu.Unlock()
	if !set.serving.Begin(1) {
		return false
	}
	if set.open == nil {
		set.open = map[*liveSocket]struct{}{}
	}
	set.open[socket] = struct{}{}
	return true
}

func (set *liveSocketSet) remove(socket *liveSocket) {
	set.mu.Lock()
	delete(set.open, socket)
	set.mu.Unlock()
	set.serving.Done()
}

func (set *liveSocketSet) all() []*liveSocket {
	set.mu.Lock()
	defer set.mu.Unlock()
	sockets := make([]*liveSocket, 0, len(set.open))
	for socket := range set.open {
		sockets = append(sockets, socket)
	}
	return sockets
}

func (set *liveSocketSet) wait() {
	set.mu.Lock()
	set.serving.Stop()
	set.mu.Unlock()
	set.serving.Wait()
}
