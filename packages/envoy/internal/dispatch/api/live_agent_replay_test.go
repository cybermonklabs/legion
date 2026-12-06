package api

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replaySession stands in for a session on its control subject, on a connection of its own to the
// NATS server Dispatch's agent-stream connection reaches through a proxy: it answers each replay
// request with the history answer set, an empty one included, and holds each request unanswered
// while hold is set. It signals asked once for every replay request, answered or held, and ignores
// the watches a view sends.
type replaySession struct {
	conn  *natsgo.Conn
	asked chan struct{}

	mu sync.Mutex
	// history is what a replay request is answered with, and held is true while requests are held
	// unanswered instead.
	history []byte
	held    bool
}

// startReplaySession subscribes a session's stand-in to plannerSessionID's control subject on the
// NATS server at url.
func startReplaySession(t *testing.T, url string) *replaySession {
	t.Helper()
	session := &replaySession{conn: testnats.Connect(t, url), asked: make(chan struct{}, 16)}
	_, err := session.conn.Subscribe(contracts.AgentStreamControlSubject(plannerSessionID), func(request *natsgo.Msg) {
		var control struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(request.Data, &control) != nil || control.Type != "replay" {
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
	return session
}

// answer has the session answer every replay request from now on with history: an empty history
// when history is empty.
func (s *replaySession) answer(history string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history, s.held = []byte(history), false
}

// hold has the session hold every replay request from now on unanswered.
func (s *replaySession) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

// publish publishes frame as the session's own, and returns once the server has it.
func (s *replaySession) publish(t *testing.T, frame agentstream.Frame) {
	t.Helper()
	if err := s.conn.Publish(contracts.AgentStreamFramesSubject(plannerSessionID), frame); err != nil {
		t.Fatalf("publish the session's frame: %v", err)
	}
	if err := s.conn.Flush(); err != nil {
		t.Fatalf("flush the session's frame: %v", err)
	}
}

// countedSource is the relay's source, counting the frames it has delivered to any view.
type countedSource struct {
	agentstream.Source
	delivered atomic.Int64
}

func (s *countedSource) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	return s.Source.Subscribe(sessionID, func(frame agentstream.Frame) {
		deliver(frame)
		s.delivered.Add(1)
	})
}

// replayRig is one row's relay: a server whose agent stream is Dispatch's own NATS connection,
// dialled with cmd/dispatch's options through a proxy the row can cut, on a fake clock no one but
// the row moves, and the session's stand-in on the same NATS server.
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
	conn := dialShutdownAgentStream(t, proxy.URL())
	source := &countedSource{Source: agentstream.NewNATS(conn)}
	fake := clocktest.New(time.Now())
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, clock: fake})
	return &replayRig{fake: fake, served: served, proxy: proxy, conn: conn, source: source, session: startReplaySession(t, url)}
}

// open starts an agent view of the session on a stream of its own, gated, so the view sends
// nothing until the row opens the gate, and returns the stream once the session has the view's
// replay request: the view has subscribed to the session's frames by then.
func (r *replayRig) open(t *testing.T) *gatedStream {
	t.Helper()
	stream := newGatedStream()
	stopOnCleanup(t, "agent", r.served.startAgentSubscription(t.Context(), stream, "agent", plannerSessionID))
	testwait.Receive(t, "the session's stand-in to get the view's replay request", r.session.asked)
	return stream
}

// endByDrop opens a view whose replay the session answers and ends it by a drop of Dispatch's own
// NATS connection, which it then restores.
func (r *replayRig) endByDrop(t *testing.T) {
	t.Helper()
	r.session.answer(`{"v":1,"kind":"replay","n":1}`)
	first := r.open(t)
	close(first.gate)
	agentFrameOf(t, first, agentEventResponder)
	agentFrameOf(t, first, agentEventReplay)
	r.proxy.Cut()
	if reason := endOf(t, first.next(t, "the end of the view the drop ended"), "agent"); reason != liveEndedBehind {
		t.Fatalf("the view open when Dispatch's NATS connection dropped ended %q, want behind", reason)
	}
	r.proxy.Restore()
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect again", r.conn.IsConnected)
}

// endByOverflow opens a view whose replay the session answers and whose page reads nothing, and
// ends it by publishing more than agentStreamBufferBytes before the page reads.
func (r *replayRig) endByOverflow(t *testing.T) {
	t.Helper()
	r.session.answer(`{"v":1,"kind":"replay","n":1}`)
	first := r.open(t)
	const size = 512 << 10
	frames := int64(agentStreamBufferBytes/size + 1)
	before := r.source.delivered.Load()
	for index := range frames {
		r.session.publish(t, paddedFrame(int(index), size))
	}
	testwait.Eventually(t, "every frame of the session to reach the view whose page reads nothing",
		func() bool { return r.source.delivered.Load()-before >= frames })
	close(first.gate)
	for {
		frame := first.next(t, "the end of the view that fell behind")
		if _, ok := frame.(LiveAgentFrame); ok {
			continue
		}
		if reason := endOf(t, frame, "agent"); reason != liveEndedBehind {
			t.Fatalf("the view that fell past its budget ended %q, want behind", reason)
		}
		return
	}
}

// A page rebuilds a view's transcript only from the session's replay, so a frame of the session
// sent before a replay lands on the transcript the page kept. When the page opens the view again -
// after a drop of Dispatch's own NATS connection, or after the view before it fell behind - the
// frames the session published in the gap are in no transcript, and a frame sent before the replay
// would lay new turns after old ones with nothing between them. The relay cannot tell such an open
// from a first one. So in each, a session that answers on its control subject but holds back its
// replay past agentStreamReplayTimeout gets no frame to the page before its replay, or the relay
// ends the view; once the session answers, the view gets the replay and then the frame within
// agentStreamWatchInterval, or the relay ends it and a view opened again gets the replay. A session
// whose history is empty has none to miss: its view stays open and gets its frames, before and
// after agentStreamReplayTimeout.
//
// Each row is a relay of its own, its agent stream Dispatch's own NATS connection to a real NATS
// server through a proxy, and a stand-in for the session on the same server. The server's clock is
// a fake only the row moves, so the replay's wait ends and the view re-arms when the row says.
// The row that drops the connection restores it before it opens the view it judges; should the
// connection's life end again while the row runs (a report of a failed redial taken late), a view
// could end by that and not by its replay, so the row fails rather than judge it.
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

// noReplayInTime is case 1: the session holds back its replay past agentStreamReplayTimeout, and a
// frame it publishes after that reaches the page only behind its replay, or the relay ends the view.
func noReplayInTime(t *testing.T, rig *replayRig) {
	t.Helper()
	const replay = `{"v":1,"kind":"replay","n":2}`
	const frame = `{"v":1,"kind":"message","seq":1}`
	rig.session.hold()
	view := rig.open(t)
	close(view.gate)
	// The session has the view's request and holds it; the view's wait for it ends on the server's
	// clock, which the row moves past it now.
	rig.fake.Set(rig.fake.Now().Add(agentStreamReplayTimeout))
	if data := agentFrameOf(t, view, agentEventResponder); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view's first frame has data %s, want the responder verdict of a session that answers", data)
	}
	rig.session.publish(t, agentstream.Frame(frame))
	rig.session.answer(replay)
	// The view re-arms the session agentStreamWatchInterval after it answered the page.
	rearm := rig.fake.Now().Add(agentStreamWatchInterval)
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

// emptyHistory is case 2: the session answers with an empty history, and its view stays open and
// gets each frame, the first before agentStreamReplayTimeout and the second after it.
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
	// The server's clock has not moved since the view asked for the replay.
	rig.session.publish(t, agentstream.Frame(first))
	if data := agentFrameOf(t, view, agentEventFrame); data != first {
		t.Fatalf("the view's frame after the empty history has data %s, want the session's first frame", data)
	}
	rig.fake.Set(rig.fake.Now().Add(agentStreamReplayTimeout))
	rig.session.publish(t, agentstream.Frame(second))
	if data := agentFrameOf(t, view, agentEventFrame); data != second {
		t.Fatalf("the view's frame after agentStreamReplayTimeout has data %s, want the session's second frame", data)
	}
	select {
	case extra := <-view.frames:
		t.Fatalf("the view of a session with an empty history sent %+v after its frames, want it open and quiet", extra)
	default:
	}
}
