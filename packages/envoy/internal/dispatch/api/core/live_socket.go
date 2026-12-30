package core

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"log/slog"

	"sync"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	LiveSocketQueue = 16

	liveSocketWriteWait = 10 * time.Second
	LiveSocketCloseWait = time.Second

	liveSocketMaxAgeReason            = "max age"
	liveSocketCredentialExpiredReason = "credential expired"
)

type LiveSocket struct {
	Conn         *gws.Conn            `json:"-" dispatch:"private"`
	Ctx          context.Context      `json:"-" dispatch:"private"`
	Cancel       context.CancelFunc   `json:"-" dispatch:"private"`
	Credential   *model.Credential    `json:"-" dispatch:"private"`
	Caller       model.Actor          `json:"-" dispatch:"private"`
	ReadMu       sync.Mutex           `json:"-" dispatch:"private"`
	Read         LiveSocketRead       `json:"-" dispatch:"private"`
	Queue        chan any             `json:"-" dispatch:"private"`
	Stream       chan LiveStreamFrame `json:"-" dispatch:"private"`
	Full         chan struct{}        `json:"-" dispatch:"private"`
	fullOnce     sync.Once
	Shut         chan struct{} `json:"-" dispatch:"private"`
	shutOnce     sync.Once
	shutCode     int
	shutReason   string
	Closed       chan struct{} `json:"-" dispatch:"private"`
	deadline     sync.Mutex
	closing      bool
	Clock        clock.Clock `json:"-" dispatch:"private"`
	readsEnd     clock.Timer
	readsDue     time.Time
	pingTag      [8]byte
	pingSent     time.Time
	roundTrip    time.Duration
	RelayClock   clock.Clock                                `json:"-" dispatch:"private"`
	RelayLatency *metrics.Histogram                         `json:"-" dispatch:"private"`
	Subs         map[string]*LiveSub                        `json:"-" dispatch:"private"`
	Ending       sync.WaitGroup                             `json:"-" dispatch:"private"`
	BeforePick   func(socket *LiveSocket, takesStream bool) `json:"-" dispatch:"private"`

	projectLostBefore int64
}

func (socket *LiveSocket) holds(scope string) bool {
	return socket.Credential.Holds(scope)
}

type LiveSocketRead struct {
	Epoch  <-chan struct{} `json:"-" dispatch:"private"`
	Viewer *model.Viewer   `json:"-" dispatch:"private"`
}

// ForgetReader makes the socket's next read of its reader ask the database.
func (socket *LiveSocket) ForgetReader() {
	socket.ReadMu.Lock()
	defer socket.ReadMu.Unlock()
	socket.Read = LiveSocketRead{}
}

// LoseProjectAfter keeps where a subscription stood when its reader lost a project, so that this
// socket's next start says so whatever way the project was lost.
func (socket *LiveSocket) LoseProjectAfter(after int64) {
	socket.ReadMu.Lock()
	defer socket.ReadMu.Unlock()
	socket.projectLostBefore = max(socket.projectLostBefore, after+1)
}

// LostProjectAfter reports whether the reader lost a project on this socket after the event since.
func (socket *LiveSocket) LostProjectAfter(since int64) bool {
	socket.ReadMu.Lock()
	defer socket.ReadMu.Unlock()
	return since < socket.projectLostBefore
}

func (socket *LiveSocket) Send(frame any) bool {
	select {
	case socket.Queue <- frame:
		return true
	default:
		socket.fullOnce.Do(func() { close(socket.Full) })
		return false
	}
}

func (socket *LiveSocket) overflowed() bool {
	select {
	case <-socket.Full:
		return true
	default:
		return false
	}
}

func (socket *LiveSocket) Ended() {
	close(socket.Closed)
	socket.Cancel()
}

func (socket *LiveSocket) shutWith(code int, reason string) {
	socket.shutOnce.Do(func() {
		socket.shutCode, socket.shutReason = code, reason
		close(socket.Shut)
	})
}

func (socket *LiveSocket) AwaitPong(wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if !socket.closing {
		socket.endReadsInLocked(wait)
	}
}

func (socket *LiveSocket) ping(pings clock.Clock) (LiveHeartbeat, error) {
	var tag [8]byte
	_, _ = cryptorand.Read(tag[:])
	socket.deadline.Lock()
	socket.pingTag, socket.pingSent = tag, pings.Now()
	beat := liveHeartbeat
	beat.RoundTripMS = float64(socket.roundTrip) / float64(time.Millisecond)
	socket.deadline.Unlock()
	return beat, socket.Conn.WriteControl(gws.PingMessage, tag[:], time.Now().Add(liveSocketWriteWait))
}

func (socket *LiveSocket) ReceivePong(payload string, at time.Time, wait time.Duration) {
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

func (socket *LiveSocket) EndReads(wait time.Duration) {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	socket.closing = true
	socket.endReadsInLocked(wait)
}

func (socket *LiveSocket) endReadsInLocked(wait time.Duration) {
	if wait <= 0 {
		socket.readsDue = time.Time{}
		if socket.readsEnd != nil {
			socket.readsEnd.Stop()
		}
		socket.endReadsNow()
		return
	}
	_ = socket.Conn.SetReadDeadline(time.Time{})
	socket.readsDue = socket.Clock.Now().Add(wait)
	if socket.readsEnd == nil {
		socket.readsEnd = socket.Clock.AfterFunc(wait, socket.endReadsIfDue)
		return
	}
	socket.readsEnd.Reset(wait)
}

func (socket *LiveSocket) endReadsIfDue() {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	if !socket.readsDue.IsZero() && !socket.Clock.Now().Before(socket.readsDue) {
		socket.endReadsNow()
	}
}

func (socket *LiveSocket) endReadsNow() {
	_ = socket.Conn.SetReadDeadline(time.Now())
}

func (socket *LiveSocket) StopReadDeadline() {
	socket.deadline.Lock()
	defer socket.deadline.Unlock()
	socket.readsDue = time.Time{}
	if socket.readsEnd != nil {
		socket.readsEnd.Stop()
	}
}

func (socket *LiveSocket) close(code int, reason string) {
	err := socket.Conn.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(code, reason), time.Now().Add(liveSocketWriteWait))
	if err != nil {
		socket.EndReads(0)
		return
	}
	socket.EndReads(LiveSocketCloseWait)
}

func (socket *LiveSocket) CloseUnserved(code int, reason string) {
	defer socket.Cancel()
	defer socket.Conn.Close()
	defer socket.StopReadDeadline()
	socket.close(code, reason)
	for {
		if _, _, err := socket.Conn.NextReader(); err != nil {
			return
		}
	}
}

func (socket *LiveSocket) Write(ctx context.Context, lifetime <-chan struct{}, pings clock.Clock, aged <-chan time.Time, readerDone <-chan struct{}) {
	ticker := clock.NewTicker(pings, DefaultStreamHeartbeat, false)
	defer ticker.Stop()
	var taken LiveStreamFrame
	for {
		if socket.overflowed() {
			slog.Info("dispatch: live socket closed: its page fell behind", "queued", LiveSocketQueue)
			socket.close(gws.CloseTryAgainLater, "")
			return
		}
		if taken.from != nil && len(socket.Queue) == 0 {
			queued := taken
			taken = LiveStreamFrame{}
			if !socket.writeStreamFrame(ctx, queued) {
				return
			}
			continue
		}
		stream := socket.Stream
		if len(socket.Queue) > 0 || taken.from != nil {
			stream = nil
		}
		if socket.BeforePick != nil {
			socket.BeforePick(socket, stream != nil)
		}
		var frame any
		select {
		case <-readerDone:
			return
		case <-socket.Full:
			continue
		case <-socket.Shut:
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
				socket.EndReads(0)
				return
			}
			if !socket.writeFrame(ctx, beat) {
				return
			}
			ticker.Next()
			continue
		case frame = <-socket.Queue:
		case queued := <-stream:
			if len(socket.Queue) > 0 {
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

func (socket *LiveSocket) writeStreamFrame(ctx context.Context, queued LiveStreamFrame) bool {
	if queued.from.Stopped.Load() {
		return true
	}
	switch frame := queued.frame.(type) {
	case EventCursorBarrier:
		frame <- queued.from.progress
		queued.from.progress.Dropped = nil
		return true
	case QueuedLiveEvent:
		select {
		case <-frame.Epoch:
			queued.from.progress.Dropped = append(queued.from.progress.Dropped, frame)
			return true
		default:
		}
		if !socket.writeFrame(ctx, frame.Wire) {
			return false
		}
		queued.from.progress.Written = frame.Position
		return true
	default:
		return socket.writeFrame(ctx, queued.frame)
	}
}

func (socket *LiveSocket) closeForCaller(ctx context.Context) {
	if errors.Is(context.Cause(ctx), ErrCredentialExpired) {
		socket.close(contracts.LiveSocketMaxAgeClose, liveSocketCredentialExpiredReason)
	} else {
		socket.close(gws.ClosePolicyViolation, "")
	}
}

func (socket *LiveSocket) writeFrame(ctx context.Context, frame any) bool {
	if ctx.Err() != nil {
		socket.closeForCaller(ctx)
		return false
	}
	var relayMillis int64
	var measured bool
	if agent, ok := frame.(LiveAgentFrame); ok && agent.Timing.Closing != 0 {
		agent.Data, relayMillis, measured = agent.Timing.relay(agent.Data, socket.RelayClock.Now())
		frame = agent
	}
	data, err := json.Marshal(frame)
	if err != nil {
		slog.Error("dispatch: live socket closed: a frame did not encode", "frame", fmt.Sprintf("%T", frame), "error", err)
		socket.close(gws.CloseInternalServerErr, "")
		return false
	}
	_ = socket.Conn.SetWriteDeadline(time.Now().Add(liveSocketWriteWait))
	if err := socket.Conn.WriteMessage(gws.TextMessage, data); err != nil {
		socket.EndReads(0)
		return false
	}
	if measured && socket.RelayLatency != nil {
		socket.RelayLatency.Observe(float64(relayMillis) / 1000)
	}
	return true
}

func (s *Server) shutAllLiveSockets(code int, reason string) {
	for _, socket := range s.LiveSockets.all() {
		socket.shutWith(code, reason)
	}
}

type LiveSocketSet struct {
	mu      sync.Mutex
	open    map[*LiveSocket]struct{}
	serving duty.Work
}

func (set *LiveSocketSet) Add(socket *LiveSocket) bool {
	set.mu.Lock()
	defer set.mu.Unlock()
	if !set.serving.Begin(1) {
		return false
	}
	if set.open == nil {
		set.open = map[*LiveSocket]struct{}{}
	}
	set.open[socket] = struct{}{}
	return true
}

func (set *LiveSocketSet) Remove(socket *LiveSocket) {
	set.mu.Lock()
	delete(set.open, socket)
	set.mu.Unlock()
	set.serving.Done()
}

func (set *LiveSocketSet) all() []*LiveSocket {
	set.mu.Lock()
	defer set.mu.Unlock()
	sockets := make([]*LiveSocket, 0, len(set.open))
	for socket := range set.open {
		sockets = append(sockets, socket)
	}
	return sockets
}

func (set *LiveSocketSet) Wait() {
	set.mu.Lock()
	set.serving.Stop()
	set.mu.Unlock()
	set.serving.Wait()
}
