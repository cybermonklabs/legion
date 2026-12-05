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
// the subscription is stopped: the responder verdict first, then any initial replay, then live
// frames and any later replay. The goroutine ends the view if it falls behind (behind), or the
// relay drops the viewer or fails it (dropped).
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
	// Report the first verdict and any change. An empty reply still completes the replay.
	var reported, responding bool
	answer := func(replay agentStreamReplay) bool {
		if !reported || responding != replay.responding {
			if !send(agentEventResponder, responderEvent(replay.responding)) {
				return false
			}
			reported, responding = true, replay.responding
		}
		return !replay.answered || len(replay.frame) == 0 || send(agentEventReplay, replay.frame)
	}
	replay := s.replayAgentStream(ctx, source, sessionID)
	if !answer(replay) {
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
	// A tick that requests a replay finishes once the loop receives its answer. In the meantime
	// the loop still sends live frames. The next tick cannot start a second request in flight.
	var retryCtx context.Context
	var replies chan agentStreamReplay
	if !replay.answered {
		var cancelRetry context.CancelFunc
		retryCtx, cancelRetry = context.WithCancel(ctx)
		defer cancelRetry()
		replies = make(chan agentStreamReplay, 1)
	}
	// The re-arm runs every agentStreamWatchInterval on the server's clock, so the session hears
	// from this viewer.
	rearm := clock.NewTicker(s.clock(), agentStreamWatchInterval, false)
	defer rearm.Stop()
	for {
		var frames []agentstream.Frame
		var size int
		var gotReply bool
		select {
		case <-ctx.Done():
			return
		case <-queue.overflow:
		case <-dropped:
		case <-queue.wake:
			frames, size = queue.take()
		case replay = <-replies:
			gotReply = true
		case <-rearm.C():
			rearm.Took()
			if err := source.Watch(sessionID); err != nil {
				stopRelay()
				s.endAgentAfterFailure(ctx, stream, sub, "re-arm the session", err)
				return
			}
			if replies == nil {
				rearm.Next()
			} else {
				go func(out chan<- agentStreamReplay) {
					out <- s.replayAgentStream(retryCtx, source, sessionID)
				}(replies)
			}
			continue
		}
		// A frame goes only while nothing has ended the view: sending what was queued after the
		// frame the budget lost would stitch a gap into the middle of the conversation, and the
		// page's subscribe replays it whole, which is the honest answer.
		if reason := endedBy(); reason != "" {
			_ = stream.SendWait(ctx, liveEnded(sub, reason))
			return
		}
		if gotReply {
			if replay.answered {
				replies = nil
			}
			if !answer(replay) {
				return
			}
			rearm.Next()
			continue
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
