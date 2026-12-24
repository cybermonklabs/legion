package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type replaySession struct {
	conn    *natsgo.Conn
	control *natsgo.Subscription
	asked   chan struct{}

	mu      sync.Mutex
	history []byte
	held    bool
}

func startReplaySession(t *testing.T, url string) *replaySession {
	t.Helper()
	session := &replaySession{conn: testnats.Connect(t, url), asked: make(chan struct{}, 16)}
	control, err := session.conn.Subscribe(contracts.AgentStreamControlSubject(plannerSessionID), func(request *natsgo.Msg) {
		var body struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(request.Data, &body) != nil || body.Type != "replay" {
			return
		}
		session.mu.Lock()
		held, history := session.held, session.history
		session.mu.Unlock()
		if !held {
			_ = request.Respond(history)
		}
		session.asked <- struct{}{}
	})
	if err != nil {
		t.Fatalf("subscribe the session's stand-in to its control subject: %v", err)
	}
	if err := session.conn.Flush(); err != nil {
		t.Fatalf("flush the session's stand-in: %v", err)
	}
	session.control = control
	return session
}

func (s *replaySession) answer(history string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history, s.held = []byte(history), false
}

func (s *replaySession) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

func (s *replaySession) leave(t *testing.T) {
	t.Helper()
	if err := s.control.Unsubscribe(); err != nil {
		t.Fatalf("take the session's stand-in off its control subject: %v", err)
	}
	if err := s.conn.Flush(); err != nil {
		t.Fatalf("flush the session's stand-in: %v", err)
	}
}

func (s *replaySession) publish(t *testing.T, frame agentstream.Frame) {
	t.Helper()
	if err := s.conn.Publish(contracts.AgentStreamFramesSubject(plannerSessionID), frame); err != nil {
		t.Fatalf("publish the session's frame: %v", err)
	}
	if err := s.conn.Flush(); err != nil {
		t.Fatalf("flush the session's frame: %v", err)
	}
}

type countedSource struct {
	agentstream.Source

	mu     sync.Mutex
	counts []*atomic.Int64
}

func (s *countedSource) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	count := new(atomic.Int64)
	s.mu.Lock()
	s.counts = append(s.counts, count)
	s.mu.Unlock()
	return s.Source.Subscribe(sessionID, func(frame agentstream.Frame) {
		deliver(frame)
		count.Add(1)
	})
}

func (s *countedSource) newest() *atomic.Int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[len(s.counts)-1]
}

type replayRig struct {
	fake    *clocktest.Fake
	served  *server
	proxy   *testnats.Proxy
	conn    *natsgo.Conn
	source  *countedSource
	session *replaySession
}

func newReplayRig(t *testing.T) *replayRig {
	t.Helper()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	conn := dialReplayAgentStream(t, proxy.URL())
	source := &countedSource{Source: agentstream.NewNATS(conn)}
	fake := clocktest.New(time.Now())
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, clock: fake})
	return &replayRig{fake: fake, served: served, proxy: proxy, conn: conn, source: source, session: startReplaySession(t, url)}
}

func dialReplayAgentStream(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	emptyEnv := func(string) (string, bool) { return "", false }
	conn, err := bus.Dial("dispatch-agent-stream", []string{url}, emptyEnv, bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
	}
	testcleanup.Add(t, conn.Close)
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
	return conn
}

func (r *replayRig) start(t *testing.T) *gatedStream {
	t.Helper()
	stream := newGatedStream()
	stopOnCleanup(t, "agent", r.served.startAgentSubscription(t.Context(), stream, "agent", plannerSessionID))
	return stream
}

func (r *replayRig) open(t *testing.T) *gatedStream {
	t.Helper()
	stream := r.start(t)
	testwait.Receive(t, "the session's stand-in to get the view's replay request", r.session.asked)
	return stream
}

func (r *replayRig) publishHeld(t *testing.T, frame agentstream.Frame) {
	t.Helper()
	count := r.source.newest()
	before := count.Load()
	r.session.publish(t, frame)
	testwait.Eventually(t, "the session's frame to reach the view", func() bool { return count.Load() > before })
}

func (r *replayRig) endByDrop(t *testing.T) {
	t.Helper()
	r.session.answer(`{"v":1,"kind":"replay","n":1}`)
	first := r.open(t)
	close(first.gate)
	agentFrameOf(t, first, agentEventResponder)
	agentFrameOf(t, first, agentEventReplay)
	r.proxy.Cut()
	if reason := endedReasonOf(t, first.next(t, "the end of the view the drop ended"), "agent"); reason != liveEndedBehind {
		t.Fatalf("the view open when Dispatch's NATS connection dropped ended %q, want behind", reason)
	}
	r.proxy.Restore()
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect again", r.conn.IsConnected)
}

func (r *replayRig) endByOverflow(t *testing.T) {
	t.Helper()
	life := r.source.Disconnected()
	requireLife := func() {
		select {
		case <-life:
			t.Fatal("Dispatch's agent-stream connection (dispatch-agent-stream) lost a life while the row overflowed the view, so the session's frames could not all reach the view, and the view could end by that loss and not by its overflow")
		default:
		}
	}
	r.session.answer(`{"v":1,"kind":"replay","n":1}`)
	first := r.open(t)
	const size = 512 << 10
	frames := int64(agentStreamBufferBytes/size + 1)
	count := r.source.newest()
	for index := range frames {
		r.session.publish(t, paddedFrame(int(index), size))
	}
	testwait.Eventually(t, "every frame of the session to reach the view whose page reads nothing",
		func() bool {
			requireLife()
			return count.Load() >= frames
		})
	close(first.gate)
	for {
		frame := first.next(t, "the end of the view that fell behind")
		if _, ok := frame.(LiveAgentFrame); ok {
			continue
		}
		requireLife()
		if reason := endedReasonOf(t, frame, "agent"); reason != liveEndedBehind {
			t.Fatalf("the view that fell past its budget ended %q, want behind", reason)
		}
		return
	}
}

// When the page opens a view again - after a drop of Dispatch's own NATS connection, or after the
// view before it fell behind - the session may have published frames the view never got. The page
// would mark a gap before a frame sent ahead of the replay, but could load that gap only from the
// cursor a replay gives, so the relay sends the replay first. The relay cannot tell such an open
// from a first one. So in each, a session that answers on its control subject but holds back its
// replay past agentStreamReplayTimeout gets no frame to the page before its replay, or the relay
// ends the view; once the session answers, the view gets the replay and then the frame within
// agentStreamWatchInterval, or the relay ends it and a view opened again gets the replay. Should
// the session stop listening instead, the relay ends the view within agentStreamWatchInterval, with
// none of the frames held for a replay, and the view the page opens again hears that the session is
// not answering. A session whose history is empty has none to miss: its view stays open and gets its
// frames, before and after agentStreamReplayTimeout.
//
// Each row is a relay of its own, its agent stream Dispatch's own NATS connection to a real NATS
// server through a proxy, and a stand-in for the session on the same server. The server's clock is
// a fake only the row moves, so the replay's wait ends and the view re-arms when the row says.
// The row that drops the connection restores it before it opens the view it judges; should the
// connection's life end again while the row runs (a report of a failed redial taken late), a view
// could end by that and not by its replay, so the row fails rather than judge it. The row that
// overflows a view fails at once in the same way should the connection's life end before that
// view's end (endByOverflow).
func TestAnAgentViewSendsNoFrameOfTheSessionBeforeItsReplay(t *testing.T) {
	t.Parallel()
	opens := []struct {
		name   string
		before func(rig *replayRig, t *testing.T)
	}{
		{name: "a first open", before: func(*replayRig, *testing.T) {}},
		{name: "an open again after a drop of Dispatch's NATS connection", before: (*replayRig).endByDrop},
		{name: "an open again after an overflow behind end", before: (*replayRig).endByOverflow},
	}
	cases := []struct {
		name string
		run  func(t *testing.T, rig *replayRig)
	}{
		{name: "no replay in time", run: noReplayInTime},
		{name: "an empty history", run: emptyHistory},
		{name: "the session leaves", run: sessionLeaves},
	}
	for _, open := range opens {
		for _, test := range cases {
			t.Run(open.name+", "+test.name, func(t *testing.T) {
				t.Parallel()
				rig := newReplayRig(t)
				open.before(rig, t)
				life := rig.source.Disconnected()
				test.run(t, rig)
				select {
				case <-life:
					t.Fatal("Dispatch's agent-stream connection lost a life while the row ran, so the view it judged could have ended by that and not by its replay")
				default:
				}
			})
		}
	}
}

func openHeld(t *testing.T, rig *replayRig) (*gatedStream, time.Time) {
	t.Helper()
	rig.session.hold()
	view := rig.open(t)
	close(view.gate)
	rig.fake.Set(rig.fake.Now().Add(agentStreamReplayTimeout))
	if data := agentFrameOf(t, view, agentEventResponder); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view's first frame has data %s, want the responder verdict of a session that answers", data)
	}
	return view, rig.fake.Now().Add(agentStreamWatchInterval)
}

func noReplayInTime(t *testing.T, rig *replayRig) {
	t.Helper()
	const replay = `{"v":1,"kind":"replay","n":2}`
	const frame = `{"v":1,"kind":"message","seq":1}`
	view, rearm := openHeld(t, rig)
	rig.publishHeld(t, agentstream.Frame(frame))
	rig.session.answer(replay)
	rig.fake.AwaitArmedAt(t, "the view's next re-arm of the session", rearm)
	rig.fake.Set(rearm)
	switch first := view.next(t, "the view's frame after its responder").(type) {
	case LiveEnded:
		if first.Sub != "agent" {
			t.Fatalf("ended = %+v, want the end of agent", first)
		}
		again := rig.open(t)
		close(again.gate)
		agentFrameOf(t, again, agentEventResponder)
		if data := agentFrameOf(t, again, agentEventReplay); data != replay {
			t.Fatalf("the view opened again after the relay ended the held one got the replay %s, want %s", data, replay)
		}
	case LiveAgentFrame:
		if first.Sub != "agent" || first.Event != agentEventReplay {
			t.Fatalf("the view got the session's %s %s with no replay before it", first.Event, first.Data)
		}
		if string(first.Data) != replay {
			t.Fatalf("the view's replay has data %s, want %s", first.Data, replay)
		}
		if data := agentFrameOf(t, view, agentEventFrame); data != frame {
			t.Fatalf("the frame after the replay has data %s, want the frame the session published while its replay was held", data)
		}
	default:
		t.Fatalf("frame = %+v, want the session's replay or the end of the view", first)
	}
}

func emptyHistory(t *testing.T, rig *replayRig) {
	t.Helper()
	const first = `{"v":1,"kind":"message","seq":1}`
	const second = `{"v":1,"kind":"message","seq":2}`
	rig.session.answer("")
	view := rig.open(t)
	close(view.gate)
	if data := agentFrameOf(t, view, agentEventResponder); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view's first frame has data %s, want the responder verdict of a session that answers", data)
	}
	rig.session.publish(t, agentstream.Frame(first))
	if data := agentFrameOf(t, view, agentEventFrame); data != first {
		t.Fatalf("the view's frame after the empty history has data %s, want the session's first frame", data)
	}
	rig.fake.Set(rig.fake.Now().Add(agentStreamReplayTimeout))
	rig.session.publish(t, agentstream.Frame(second))
	if data := agentFrameOf(t, view, agentEventFrame); data != second {
		t.Fatalf("the view's frame after agentStreamReplayTimeout has data %s, want the session's second frame", data)
	}
}

func sessionLeaves(t *testing.T, rig *replayRig) {
	t.Helper()
	view, rearm := openHeld(t, rig)
	rig.publishHeld(t, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	rig.session.leave(t)
	rig.fake.AwaitArmedAt(t, "the view's next re-arm of the session", rearm)
	next := rearm.Add(agentStreamWatchInterval)
	before := armedCountAt(rig.fake, next)
	rig.fake.Set(rearm)
	first := testwait.Until(t, "the view's frame after the re-arm that found nobody listening, or its next re-arm armed",
		func() (any, bool) {
			select {
			case frame := <-view.frames:
				return frame, true
			default:
			}
			return nil, armedCountAt(rig.fake, next) > before
		})
	if first == nil {
		select {
		case first = <-view.frames:
		default:
			t.Fatalf("the held view was not ended at the re-arm that found nobody listening on the session's control subject")
		}
	}
	ended, ok := first.(LiveEnded)
	if !ok || ended.Sub != "agent" {
		t.Fatalf("frame = %+v, want the end of agent", first)
	}
	again := rig.start(t)
	close(again.gate)
	if data := agentFrameOf(t, again, agentEventResponder); data != `{"v":1,"responding":false}` {
		t.Fatalf("the view opened again after the session left has data %s, want the responder answer of false", data)
	}
}

func agentFrameOf(t *testing.T, stream *gatedStream, event string) string {
	t.Helper()
	frame, ok := stream.next(t, "the "+event+" of agent").(LiveAgentFrame)
	if !ok || frame.Sub != "agent" || frame.Event != event {
		t.Fatalf("frame = %+v, want the %s of agent", frame, event)
	}
	return string(frame.Data)
}

func endedReasonOf(t *testing.T, frame any, sub string) string {
	t.Helper()
	ended, ok := frame.(LiveEnded)
	if !ok || ended.Sub != sub {
		t.Fatalf("frame = %+v, want the end of %s", frame, sub)
	}
	return ended.Reason
}

func armedCountAt(fake *clocktest.Fake, at time.Time) int {
	count := 0
	for _, armed := range fake.Armed() {
		if armed.Equal(at) {
			count++
		}
	}
	return count
}

func paddedFrame(seq, size int) agentstream.Frame {
	head := fmt.Sprintf(`{"seq":%d,"pad":"`, seq)
	return agentstream.Frame(head + strings.Repeat("x", size-len(head)-len(`"}`)) + `"}`)
}
