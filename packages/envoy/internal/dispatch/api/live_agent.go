package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The agent view is one live session's own conversation on a page's live socket: its turns, tool
// calls and streamed output, relayed from the session itself (agentstream), one agent frame each.
// It keeps every rule of the agent stream (agent_stream.go): a person's alone, nothing written, no
// frame's bytes logged.
//
// A subscription subscribes to the session's frames before anything else, which is what makes the
// replay safe to stitch on: a frame the session publishes while the replay request is in flight
// lands in the subscription's buffer rather than falling between the two. It then tells the session
// a viewer is attached, since a session publishes only while one is, and asks for the replay. All
// of it runs on the subscription's own goroutine, the replay's wait of up to
// agentStreamReplayTimeout and every re-arm included, so the socket's read loop never waits on a
// session.
//
// A viewer that cannot keep up ends its subscription (behind) rather than losing a frame. The relay
// never parses a frame, so it cannot tell a superseded snapshot from a tool result or the settled
// frame of an earlier message, and dropping the wrong one leaves a tool call reading "running…"
// until the page reloads. Ending costs the page a subscribe, and the subscribe rebuilds from the
// session's own replay, which is exactly the state that was lost.

// The events an agent frame names: whether anyone answers on the session's control subject, the
// history the session can still replay, and one frame it published.
const (
	agentEventResponder = "responder"
	agentEventReplay    = "replay"
	agentEventFrame     = "frame"
)

// startAgentView checks an agent view, then starts the view's subscription. Only a credential
// acting as its person may watch a session's conversation — the person scope, which /ws/live
// cannot take from the route table because it is one socket serving every view — and the view
// names its kind and a session uuid alone; a deployment with no relay (no NATS) has nothing to
// watch. The refusal is the route gate's code (apicode.OAuthScopeRequired), by the name /api/v1
// gives it, as a frame names every code apicode declares (liveRefusal, which names the socket's own
// INVALID_FRAME and TOO_MANY_SUBSCRIPTIONS, codes apicode does not declare, by their own names); a
// frame carries no HTTP header, so it carries no WWW-Authenticate challenge beside it.
func (s *server) startAgentView(ctx context.Context, stream liveStreamer, sub string, view LiveView, _ *EventsLiveResume) (liveSubscription, *LiveError) {
	if !stream.Holds(model.ScopePerson) {
		refusal := liveRefusal(sub, apicode.OAuthScopeRequired.V1Name(), "this socket's credential does not hold the "+
			model.ScopePerson+" scope, which watching an agent's conversation requires")
		return nil, &refusal
	}
	if view.Window != nil || view.Query != nil || view.At != nil {
		refusal := liveRefusal(sub, "INVALID_FRAME", "an agent view names its kind and its session_id and nothing else")
		return nil, &refusal
	}
	raw := ""
	if view.SessionID != nil {
		raw = *view.SessionID
	}
	sessionID, problem := agentStreamSessionID(raw)
	if problem != "" {
		refusal := liveRefusal(sub, apicode.SessionIDInput.V1Name(), problem)
		return nil, &refusal
	}
	if s.deps.AgentStream == nil {
		refusal := liveRefusal(sub, apicode.StreamUnavailable.V1Name(), "this deployment has no agent conversation relay (it needs NATS)")
		return nil, &refusal
	}
	return s.startAgentSubscription(ctx, stream, sub, sessionID), nil
}

// startAgentSubscription starts sub's view of sessionID's conversation on a goroutine of its own and
// returns at once. The goroutine writes the subscription's frames through stream until ctx ends or
// the subscription is stopped: the responder verdict first, then the session's replay when it has
// one, then each frame the session publishes, and an ended frame should the view fall behind, its
// caller no longer read the session or come to see otherwise (behind), or the relay drop the viewer
// or fail it (dropped).
func (s *server) startAgentSubscription(ctx context.Context, stream liveStreamer, sub string, sessionID string) liveSubscription {
	running := runSubscription(ctx, func(ctx context.Context) { s.relayAgentConversation(ctx, stream, sub, sessionID) })
	running.agentExit = &s.natsExit
	return running
}

// relayAgentConversation is one agent subscription's whole life: it returns once the subscription
// has ended, on its own or because ctx did.
//
// A session whose conversation the caller may not read (agentSessionHidden) answers as one nobody
// holds: the no-responder verdict and nothing after it, and the relay never subscribes to the
// session, tells it a viewer is attached or asks for its replay. The view relays the session's raw
// transcript, which holds whatever the session read, so the rule is asked again, under the viewer
// the socket holds then, before the session's replay, before each batch of its frames and before
// each re-arm: a write that ties the session to a project the caller does not see commits before
// the session publishes the frame after it, and only a read here, after that commit, orders the
// rule before the frame. A session the caller may no longer read ends the view (behind), and so
// does a move of the socket's sight (refreshSight); the page subscribes again and is answered as
// above.
func (s *server) relayAgentConversation(ctx context.Context, stream liveStreamer, sub, sessionID string) {
	sight := sightOf(stream)
	hidden, err := s.agentSessionHidden(sight.Viewing(ctx), sessionID)
	if err != nil {
		s.endAgentAfterFailure(ctx, stream, sub, "read whether the caller sees the session", err)
		return
	}
	if hidden {
		if stream.SendWait(ctx, liveAgentFrame(sub, agentEventResponder, responderEvent(false))) != nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-sight.moved:
			_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
		}
		return
	}
	source := s.deps.AgentStream
	queue := newAgentStreamQueue()
	// queue.overflow closes once a frame would take the view past its budget; dropped once the
	// relay ended this viewer, which only the in-memory source's test hook does
	// (agentstream.Memory.Drop): a session's own frame is never nil. The e2e suite has no other way
	// to make a page rebuild its transcript from a second replay.
	dropped := make(chan struct{})
	var droppedOnce sync.Once
	unsubscribe, err := source.Subscribe(sessionID, func(frame agentstream.Frame) {
		if frame == nil {
			droppedOnce.Do(func() { close(dropped) })
			return
		}
		queue.push(frame)
	})
	if err != nil {
		s.endAgentAfterFailure(ctx, stream, sub, "subscribe to the session's frames", err)
		return
	}
	var stopRelayOnce sync.Once
	stopRelay := func() { stopRelayOnce.Do(unsubscribe) }
	defer stopRelay()
	// The session publishes only while a viewer is attached, so it has to hear from this one
	// before the first turn, not after it.
	if err := source.Watch(sessionID); err != nil {
		stopRelay()
		s.endAgentAfterFailure(ctx, stream, sub, "tell the session a viewer is attached", err)
		return
	}

	skipped := 0
	defer func() {
		if skipped > 0 {
			slog.Warn("dispatch: skipped agent frames that are not JSON", "skipped", skipped)
		}
	}()
	// send writes data, which the socket carries as JSON it never parses, as sub's agent frame named
	// event. A session's bytes that are not JSON could not be carried at all (the writer would close
	// the socket), so they are skipped and counted. It is false once the subscription has ended.
	send := func(event string, data []byte) bool {
		if !json.Valid(data) {
			skipped++
			return true
		}
		return stream.SendWait(ctx, liveAgentFrame(sub, event, data)) == nil
	}
	// endView ends the view (behind) and tells the session nothing more; it is always false.
	endView := func() bool {
		stopRelay()
		_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
		return false
	}
	// stillReads asks the rule again under the viewer the socket holds now, and reports whether the
	// view goes on: a sight that moved, a session the caller may no longer read and a failed read
	// each end it. A viewer that sees every project reads the session (agentSessionHidden), so its
	// view goes on with no context built for the ask.
	stillReads := func() bool {
		if sight.hasMoved() {
			return endView()
		}
		if sight.SeesEveryProject(ctx) {
			return true
		}
		hidden, err := s.agentSessionHidden(sight.Viewing(ctx), sessionID)
		if err != nil {
			stopRelay()
			s.endAgentAfterFailure(ctx, stream, sub, "read whether the caller still sees the session", err)
			return false
		}
		if hidden {
			return endView()
		}
		return true
	}
	// answer says whether anyone is listening on the session's control subject, which says whether
	// it can stream at all - every plugin release that can answers, and one that predates the live
	// view never does - and then sends the history it answered with, once the rule is asked again
	// (stillReads). A session that answers with nothing has simply not spoken yet, and a replay that
	// failed for any other reason leaves the viewer the live conversation with no history behind it.
	answer := func(replay agentstream.Frame, responding bool) bool {
		if !send(agentEventResponder, responderEvent(responding)) {
			return false
		}
		return len(replay) == 0 || (stillReads() && send(agentEventReplay, replay))
	}
	replay, responding := s.replayAgentStream(ctx, source, sessionID)
	if !answer(replay, responding) {
		return
	}

	// endedBy is why the view has ended, or "": it fell past its budget and lost a frame, or the
	// relay dropped it as a lost connection does.
	endedBy := func() string {
		select {
		case <-queue.overflow:
			return liveEndedBehind
		default:
		}
		select {
		case <-dropped:
			return liveEndedDropped
		default:
			return ""
		}
	}
	// tick is one re-arm's work: the session hears again that a viewer is attached and, while it
	// has not answered on its control subject, is asked again for its replay. It is false once the
	// view has ended.
	tick := func() bool {
		if err := source.Watch(sessionID); err != nil {
			stopRelay()
			s.endAgentAfterFailure(ctx, stream, sub, "re-arm the session", err)
			return false
		}
		if responding {
			return true
		}
		// The session was not on its control subject when this viewer arrived. It may be now - a
		// session restarted onto a plugin that streams - so every re-arm asks again, and the first
		// answer delivers its history without the page subscribing again.
		retry, answered := s.replayAgentStream(ctx, source, sessionID)
		if !answered {
			return true
		}
		responding = true
		return answer(retry, true)
	}
	// The re-arm runs every agentStreamWatchInterval on the server's clock, so the session hears
	// from this viewer.
	rearm := clock.NewTicker(s.clock(), agentStreamWatchInterval, false)
	defer rearm.Stop()
	for {
		var frames []agentstream.Frame
		var size int
		select {
		case <-ctx.Done():
			return
		case <-sight.moved:
			endView()
			return
		case <-queue.overflow:
		case <-dropped:
		case <-queue.wake:
			frames, size = queue.take()
		case <-rearm.C():
			rearm.Took()
			// The session hears from this viewer again only while the caller may still read it.
			if !stillReads() {
				return
			}
			if !tick() {
				return
			}
			rearm.Next()
			continue
		}
		// A frame goes only while nothing has ended the view: sending what was queued after the
		// frame the budget lost would stitch a gap into the middle of the conversation, and the
		// page's subscribe replays it whole, which is the honest answer.
		if reason := endedBy(); reason != "" {
			_ = stream.SendWait(ctx, liveEnded(sub, reason))
			return
		}
		if len(frames) > 0 && !stillReads() {
			return
		}
		for _, frame := range frames {
			if !send(agentEventFrame, frame) {
				return
			}
		}
		queue.release(size)
	}
}

// agentSessionHidden reports whether the viewer ctx carries may not read session's conversation:
// dispatch_session_content_visible, the session content rule (access.SessionContentClause) over the
// viewer, since the view relays the session's transcript, which holds whatever the session read: no
// viewer reads a session that acted in or reached a project it does not see, and one that names no
// list is bounded by the sight of the people tied to it (session_owners). A viewer that sees every
// project (model.Viewer.SeesEveryProject), or the session's own, reads it whatever the database
// holds, so nothing is asked; any other is asked on the request store under its viewer. A
// context that carries no viewer is refused (store.ErrNoViewer) rather than read as the server's
// own work.
func (s *server) agentSessionHidden(ctx context.Context, session string) (bool, error) {
	if err := store.RequireViewer(ctx); err != nil {
		return false, err
	}
	viewer, _ := store.ViewerFrom(ctx)
	if viewer.SeesEveryProject() || (viewer.Session != "" && viewer.Session == session) {
		return false, nil
	}
	var visible bool
	err := s.deps.Store.Pool.QueryRow(ctx, `select public.dispatch_session_content_visible($1)`, session).Scan(&visible)
	return !visible, err
}

// endAgentAfterFailure ends a view whose relay call failed with an ended frame (dropped), so its
// page subscribes again rather than watching a session that never hears of it. It waits
// agentStreamRetry on the server's clock first: a page answers an ended frame by subscribing again
// at once, and a relay that keeps failing would otherwise have the page and the subscription take
// turns as fast as the failure comes back. A view whose own context ended (stopped, or its socket
// closed) sends nothing.
func (s *server) endAgentAfterFailure(ctx context.Context, stream liveStreamer, sub, what string, err error) {
	if ctx.Err() != nil {
		return
	}
	slog.Warn("dispatch: an agent view could not "+what+"; it ends, and its page subscribes again", "error", err)
	if s.clock().Sleep(ctx, agentStreamRetry) != nil {
		return
	}
	_ = stream.SendWait(ctx, liveEnded(sub, liveEndedDropped))
}

// liveAgentFrame is sub's agent frame named event, carrying data: the session's own JSON, or the
// responder verdict Dispatch writes (responderEvent).
func liveAgentFrame(sub, event string, data []byte) LiveAgentFrame {
	return LiveAgentFrame{Type: "agent", Sub: sub, Event: event, Data: data}
}
