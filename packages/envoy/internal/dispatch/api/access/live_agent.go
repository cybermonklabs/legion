package access

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	agentEventResponder = "responder"
	agentEventReplay    = "replay"
	agentEventFrame     = "frame"
)

func (s *Server) StartAgentView(ctx context.Context, stream core.LiveStreamer, sub string, view core.LiveView, _ *core.EventsLiveResume) (core.LiveSubscription, *dispatchwire.LiveError) {
	if !stream.Holds(model.ScopePerson) {
		refusal := core.LiveRefusal(sub, apicode.OAuthScopeRequired, "this socket's credential does not hold the "+
			model.ScopePerson+" scope, which watching an agent's conversation requires")
		return nil, &refusal
	}
	if view.Window != nil || view.Query != nil || view.At != nil {
		refusal := core.LiveRefusal(sub, apicode.InvalidFrame, "an agent view names its kind and its session_id and nothing else")
		return nil, &refusal
	}
	raw := ""
	if view.SessionID != nil {
		raw = *view.SessionID
	}
	sessionID, problem := core.AgentStreamSessionID(raw)
	if problem != "" {
		refusal := core.LiveRefusal(sub, apicode.SessionIDInput, problem)
		return nil, &refusal
	}
	if s.Deps.AgentStream == nil {
		refusal := core.LiveRefusal(sub, apicode.StreamUnavailable, "this deployment has no agent conversation relay (it needs NATS)")
		return nil, &refusal
	}
	return s.StartAgentSubscription(ctx, stream, sub, sessionID), nil
}

func (s *Server) StartAgentSubscription(ctx context.Context, stream core.LiveStreamer, sub string, sessionID string) core.LiveSubscription {
	running := s.RunSubscription(ctx, &s.AgentSubscriptions, func(ctx context.Context) { s.serveAgentView(ctx, stream, sub, sessionID) })
	running.agentExit = &s.NatsExit
	return running
}

func (s *Server) serveAgentView(ctx context.Context, stream core.LiveStreamer, sub, sessionID string) {
	const question = "read whether its reader may see the session"
	withdraw := func() {
		if live, ok := stream.(*core.LiveSubscriptionStream); ok {
			live.Withdrawn.Store(true)
		}
	}
	end := func(reason string) {
		if reason != "" {
			_ = stream.SendWait(ctx, liveEnded(sub, reason))
		}
	}
	seen, epoch, err := s.streamReadsSession(ctx, stream, sessionID)
	if err != nil {
		end(s.agentViewFailed(ctx, question, err))
		return
	}
	viewCtx, stop := context.WithCancel(ctx)
	ended := make(chan string, 1)
	var relaying duty.Work
	relaying.Go(func() {
		defer close(ended)
		if seen {
			ended <- s.relayAgentConversation(viewCtx, stream, sub, sessionID)
		} else {
			holdUnseenAgentView(viewCtx, stream, sub)
		}
	})
	defer func() {
		stop()
		relaying.Wait()
	}()
	for {
		var reason string
		select {
		case reason = <-ended:
			withdraw()
		case <-epoch:
			again, next, err := s.streamReadsSession(ctx, stream, sessionID)
			if err == nil && again == seen {
				epoch = next
				continue
			}
			withdraw()
			stop()
			reason = liveEndedBehind
			if err != nil {
				reason = s.agentViewFailed(ctx, question, err)
			}
		}
		end(reason)
		return
	}
}

func holdUnseenAgentView(ctx context.Context, stream core.LiveStreamer, sub string) {
	if stream.SendWait(ctx, liveAgentFrame(sub, agentEventResponder, responderEvent(false))) == nil {
		<-ctx.Done()
	}
}

func (s *Server) streamReadsSession(ctx context.Context, stream core.LiveStreamer, sessionID string) (bool, <-chan struct{}, error) {
	ctx, cancel := cmp.Or[clock.Clock](s.Deps.SocketAccessClock, clock.Real()).WithTimeout(ctx, agentStreamSightTimeout)
	defer cancel()
	readerCtx, epoch, err := s.socketViewContext(ctx, stream)
	if err != nil {
		return false, nil, err
	}
	viewer := socketViewer(readerCtx)
	seen, err := s.readsSessionContent(readerCtx, viewer, sessionID)
	return seen, epoch, err
}

func (s *Server) readsSessionContent(ctx context.Context, viewer model.Viewer, sessionID string) (seen bool, err error) {
	if access.SeesEveryRow(viewer) {
		return true, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	err = s.Deps.Store.Pool.QueryRow(ctx, `select `+access.SessionContentClause("$1::text", "$2"),
		sessionID, access.VisibilityArgument(viewer)).Scan(&seen)
	return seen, err
}

func (s *Server) relayAgentConversation(ctx context.Context, stream core.LiveStreamer, sub, sessionID string) string {
	source := s.Deps.AgentStream
	queue := newAgentStreamQueue()
	lost := source.Disconnected()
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
		return s.agentViewFailed(ctx, "subscribe to the session's frames", err)
	}
	var stopRelayOnce sync.Once
	stopRelay := func() { stopRelayOnce.Do(unsubscribe) }
	defer stopRelay()
	if err := source.Watch(sessionID); err != nil {
		stopRelay()
		return s.agentViewFailed(ctx, "tell the session a viewer is attached", err)
	}

	skipped := 0
	defer func() {
		if skipped > 0 {
			slog.Warn("dispatch: skipped agent frames that are not JSON", "skipped", skipped)
		}
	}()
	clk := s.Clock()
	var wire agentFrameWire
	send := func(event string, data []byte) bool {
		frame := liveAgentFrame(sub, event, data)
		if event == agentEventFrame {
			frame.Data, frame.Timing = wire.prepare(data)
		} else if !json.Valid(data) {
			frame.Data = nil
		}
		if frame.Data == nil {
			skipped++
			return true
		}
		return stream.SendWait(ctx, frame) == nil
	}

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
	asks, endAsks := context.WithCancel(ctx)
	var open sync.WaitGroup
	defer open.Wait()
	defer endAsks()
	failed := func(what string, err error) string {
		endAsks()
		stopRelay()
		return s.agentViewFailed(ctx, what, err)
	}
	state, crowded := replayAsked, false
	holdsFrames := func() bool { return state == replayAsked || state == replayConnecting || state == replayUnanswered }
	reach := func(reply AgentStreamReplay) bool {
		if reply.state == replayConnecting {
			// Nobody knows yet whether the session answers: the page keeps what it was told, and the view holds the
			// session's frames.
			if state != replayUnanswered {
				state, crowded = replayConnecting, false
			}
			return true
		}
		responds := reply.state != replayNoResponder
		news := state == replayAsked || state == replayConnecting || responds != (state != replayNoResponder) || reply.crowded != crowded
		state, crowded = reply.state, reply.crowded
		return !news || send(agentEventResponder, reply.responderEvent())
	}
	replies := make(chan AgentStreamReplay)
	rearm := clk.NewTimer(agentStreamWatchInterval)
	defer rearm.Stop()
	var firstAsked time.Time
	ask := func() {
		now := clk.Now()
		if firstAsked.IsZero() {
			firstAsked = now
		}
		// Each wait is as long as the time since the first request, so a busy session gets few of them.
		rearm.ResetAt(now.Add(min(max(now.Sub(firstAsked), agentStreamReplayTimeout), agentStreamWatchInterval)))
		open.Go(func() {
			reply := s.ReplayAgentStream(asks, stream, source, sessionID)
			select {
			case replies <- reply:
			case <-asks.Done():
			}
		})
	}
	ask()
	for {
		var frames []agentstream.Frame
		var size int
		var reply AgentStreamReplay
		var gotReply bool
		wake, answers := queue.wake, replies
		if holdsFrames() {
			wake = nil
		}
		if state == replayAnswered {
			answers = nil
		}
		select {
		case <-ctx.Done():
			return ""
		case <-queue.overflow:
		case <-lost:
		case <-dropped:
		case <-wake:
			frames, size = queue.take()
		case reply = <-answers:
			gotReply = true
		case <-rearm.C():
			if endedBy() != "" {
				break
			}
			if !firstAsked.IsZero() {
				late := AgentStreamReplay{state: replayConnecting}
				if !source.Connecting(sessionID) {
					late.state = replayUnanswered
					s.AgentReplaysUnanswered.Inc()
				}
				if !reach(late) {
					return ""
				}
			}
			if err := source.Watch(sessionID); err != nil {
				return failed("re-arm the session", err)
			}
			if state == replayAnswered {
				rearm.ResetAt(clk.Now().Add(agentStreamWatchInterval))
			} else {
				ask()
			}
			continue
		}
		if reason := endedBy(); reason != "" {
			if reason == liveEndedDropped && !holdsFrames() {
				last, _ := queue.take()
				for _, frame := range append(frames, last...) {
					if !send(agentEventFrame, frame) {
						return ""
					}
				}
				_, _ = flushEventWrites(ctx, stream)
			}
			return reason
		}
		if gotReply {
			switch {
			case reply.readerErr != nil:
				return failed("read the socket's reader before a replay", reply.readerErr)
			case reply.state == replayUnanswered:
				continue
			case reply.state == replayNoResponder && state == replayUnanswered:
				// The session has stopped listening. The page opens its next view at once, which asks it anew.
				return liveEndedBehind
			case reply.state == replayAnswered:
				endAsks()
				if s.AgentReplayLatency != nil {
					s.AgentReplayLatency.Observe(clk.Now().Sub(firstAsked).Seconds())
				}
			}
			if !reach(reply) || len(reply.frame) > 0 && !send(agentEventReplay, reply.frame) {
				return ""
			}
			firstAsked = time.Time{}
			rearm.ResetAt(clk.Now().Add(agentStreamWatchInterval))
			continue
		}
		for _, frame := range frames {
			if !send(agentEventFrame, frame) {
				return ""
			}
		}
		queue.release(size)
	}
}

func (s *Server) agentViewFailed(ctx context.Context, what string, err error) (reason string) {
	if ctx.Err() != nil {
		return ""
	}
	s.Log().Warn("dispatch: an agent view could not "+what+"; it ends, and its page subscribes again", "error", err)
	if s.Clock().Sleep(ctx, agentStreamRetry) != nil {
		return ""
	}
	return liveEndedDropped
}

func liveAgentFrame(sub, event string, data []byte) core.LiveAgentFrame {
	return core.LiveAgentFrame{Type: "agent", Sub: sub, Event: event, Data: data}
}

type agentFrameWire struct {
	reader  bytes.Buffer
	decoder jsontext.Decoder
}

func (w *agentFrameWire) prepare(data []byte) ([]byte, core.AgentFrameTiming) {
	w.reader = *bytes.NewBuffer(data)
	d := &w.decoder
	d.Reset(&w.reader, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	defer func() {
		w.reader = bytes.Buffer{}
		d.Reset(&w.reader)
	}()
	if d.PeekKind() != '{' {
		if json.Valid(data) {
			return data, core.AgentFrameTiming{}
		}
		return nil, core.AgentFrameTiming{}
	}
	if _, err := d.ReadToken(); err != nil {
		return nil, core.AgentFrameTiming{}
	}
	opening := int(d.InputOffset())
	var output, hasPublishedAt bool
	publishedAt := int64(-1)
	type span struct{ start, end int }
	var relayFields []span
	for d.PeekKind() == '"' {
		start := int(d.InputOffset())
		key, err := d.ReadToken()
		if err != nil {
			return nil, core.AgentFrameTiming{}
		}
		name := key.String()
		if name == "kind" && d.PeekKind() == '"' {
			kind, err := d.ReadToken()
			if err != nil {
				return nil, core.AgentFrameTiming{}
			}
			switch kind.String() {
			case "message", "tool-result":
				output = true
			default:
				output = false
			}
			continue
		}
		value, err := d.ReadValue()
		if err != nil {
			return nil, core.AgentFrameTiming{}
		}
		switch name {
		case "kind":
			output = false
		case "publishedAt":
			if !hasPublishedAt && len(value) <= 16 {
				if at, err := strconv.ParseInt(string(value), 10, 64); err == nil && at >= 0 && at <= core.MaxEpochMillis {
					publishedAt = at
				}
			} else {
				publishedAt = -1
			}
			hasPublishedAt = true
		case "relayedAt":
			end := int(d.InputOffset())
			if last := len(relayFields) - 1; last >= 0 && relayFields[last].end == start {
				relayFields[last].end = end
			} else {
				relayFields = append(relayFields, span{start, end})
			}
		}
	}
	if token, err := d.ReadToken(); err != nil || token.Kind() != '}' {
		return nil, core.AgentFrameTiming{}
	}
	closing := int(d.InputOffset()) - 1
	if len(bytes.Trim(data[closing+1:], " \t\r\n")) != 0 {
		return nil, core.AgentFrameTiming{}
	}
	if !output {
		publishedAt = -1
	}
	if len(relayFields) == 0 {
		if publishedAt < 0 {
			return data, core.AgentFrameTiming{}
		}
		return data, core.AgentFrameTiming{PublishedAt: publishedAt, Closing: closing}
	}
	clean := make([]byte, 0, len(data))
	copied := 0
	for _, field := range relayFields {
		clean = append(clean, data[copied:field.start]...)
		copied = field.end
		if field.start == opening {
			copied += bytes.IndexByte(data[copied:closing], ',') + 1
		}
	}
	clean = append(clean, data[copied:closing]...)
	timing := core.AgentFrameTiming{}
	if publishedAt >= 0 {
		timing = core.AgentFrameTiming{PublishedAt: publishedAt, Closing: len(clean)}
	}
	return append(clean, data[closing:]...), timing
}
