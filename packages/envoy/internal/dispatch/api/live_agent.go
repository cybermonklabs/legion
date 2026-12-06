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
// A session that answers no replay request in time gets none of its frames to the page until it
// answers a re-arm's request: the page rebuilds its transcript only from a replay, and a view it
// opens again after a gap would otherwise lay the session's new frames on the transcript it kept.
// Should such a session stop listening instead, the view ends (behind), and the one the page opens
// again is told that nobody answers.
//
// A viewer that cannot keep up ends its subscription (behind) rather than losing a frame. The relay
// never parses a frame, so it cannot tell a superseded snapshot from a tool result or the settled
// frame of an earlier message, and dropping the wrong one leaves a tool call reading "running…"
// until the page reloads. Ending costs the page a subscribe, and the subscribe rebuilds from the
// session's own replay, which is exactly the state that was lost.
//
// A loss of Dispatch's own connection to the sessions ends every view that was open then, the same
// way (behind). Core NATS keeps nothing, so a frame a session publishes before nats.go has
// subscribed again on a new connection reaches no view, and the reconnect says nothing of it. A
// page can prove two frames adjacent only within one subscription, so a gap ends the view rather
// than being stitched into its transcript, and the subscribe rebuilds from the replay.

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
// one, then each frame the session publishes, and an ended frame should the view fall behind,
// Dispatch's connection to the sessions be lost, or the session stop listening while the view holds
// its frames for a replay (behind), or the relay drop the viewer or fail it (dropped).
func (s *server) startAgentSubscription(ctx context.Context, stream liveStreamer, sub string, sessionID string) liveSubscription {
	running := runSubscription(ctx, func(ctx context.Context) { s.relayAgentConversation(ctx, stream, sub, sessionID) })
	running.agentExit = &s.natsExit
	return running
}

// relayAgentConversation is one agent subscription's whole life: it returns once the subscription
// has ended, on its own or because ctx did.
func (s *server) relayAgentConversation(ctx context.Context, stream liveStreamer, sub, sessionID string) {
	source := s.deps.AgentStream
	queue := newAgentStreamQueue()
	// lost closes once Dispatch's connection to the sessions is lost, and with it every frame a
	// session publishes until nats.go has subscribed again. It is taken before the subscribe, so a
	// loss between the two ends the view too.
	lost := source.Disconnected()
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
	// The session's answer to a replay request says whether anyone is listening on its control
	// subject, which says whether it can stream at all - every plugin release that can answers, and
	// one that predates the live view never does - and carries the history the session can still
	// replay. A session that answers with nothing has simply not spoken yet.
	//
	// state is the best answer the session has given a replay request, and the one fact the view
	// keeps of it. The page's verdict is whether anyone answers (state above replayNoResponder). A
	// view whose session has answered no request in time (replayUnanswered) holds the session's
	// frames back from the page until it does: such a session may have published frames this view
	// never got - the page opened it again after a drop of the connection, or after the view before
	// it fell behind - and the page rebuilds its transcript only from a replay, so a frame sent
	// before one would land on the transcript the page kept, with the missing ones neither shown nor
	// marked. The view cannot tell such an open from a first one, so it holds the frames of each. A
	// session nobody answers for holds nothing back: what it publishes reaches the page as it comes,
	// and its first answer at a re-arm replays its history all the same.
	replay, state := s.replayAgentStream(ctx, source, sessionID)
	if !send(agentEventResponder, responderEvent(state != replayNoResponder)) {
		return
	}
	if len(replay) > 0 && !send(agentEventReplay, replay) {
		return
	}

	// endedBy is why the view has ended, or "": it fell past its budget and lost a frame, or its
	// frames were lost with Dispatch's connection to the sessions (behind); or the relay dropped it
	// (dropped).
	endedBy := func() string {
		select {
		case <-queue.overflow:
			return liveEndedBehind
		case <-lost:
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
	// tick is one re-arm's work: the session hears again that a viewer is attached and, until it
	// has answered a replay request, is asked again for its replay. It is false once the view has
	// ended.
	tick := func() bool {
		if err := source.Watch(sessionID); err != nil {
			stopRelay()
			s.endAgentAfterFailure(ctx, stream, sub, "re-arm the session", err)
			return false
		}
		if state == replayAnswered {
			return true
		}
		// The session was not on its control subject when this viewer arrived, or did not answer
		// in time. It may now - a session restarted onto a plugin that streams, a slow one, or one
		// whose connection came back - so every re-arm asks again, and the first answer delivers its
		// history without the page subscribing again, and then whatever the view held.
		retry, answered := s.replayAgentStream(ctx, source, sessionID)
		switch {
		case state == replayUnanswered && answered == replayNoResponder:
			// The session of a held view stopped listening: the frames it held have no replay to
			// stand behind, and the page still reads the session as answering. The view ends, as
			// one that lost frames does (behind), and the one the page opens again is told at its
			// open that nobody answers, which the page shows above the turns it kept.
			_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
			return false
		case answered <= state:
			return true
		}
		if state == replayNoResponder && !send(agentEventResponder, responderEvent(true)) {
			return false
		}
		state = answered
		return len(retry) == 0 || send(agentEventReplay, retry)
	}
	// The re-arm runs every agentStreamWatchInterval on the server's clock, so the session hears
	// from this viewer.
	rearm := clock.NewTicker(s.clock(), agentStreamWatchInterval, false)
	defer rearm.Stop()
	for {
		var frames []agentstream.Frame
		var size int
		// A held view takes no frame from its queue until the session answers: the push that queued
		// one left the wake set, so the first loop after the answer sends them, behind the replay.
		wake := queue.wake
		if state == replayUnanswered {
			wake = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-queue.overflow:
		case <-lost:
		case <-dropped:
		case <-wake:
			frames, size = queue.take()
		case <-rearm.C():
			rearm.Took()
			// A view that has already ended re-arms nothing and ends below, for its own reason: a
			// watch over a lost connection would fail and end it dropped instead of behind.
			if endedBy() != "" {
				break
			}
			if !tick() {
				return
			}
			rearm.Next()
			continue
		}
		// A frame goes only while nothing has ended the view: sending what was queued after the
		// frame the budget or the lost connection lost would stitch a gap into the middle of the
		// conversation, and the page's subscribe replays it whole, which is the honest answer.
		if reason := endedBy(); reason != "" {
			_ = stream.SendWait(ctx, liveEnded(sub, reason))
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
