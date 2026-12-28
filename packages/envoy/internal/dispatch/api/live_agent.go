package api

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	agentEventResponder = "responder"
	agentEventReplay    = "replay"
	agentEventFrame     = "frame"
)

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
	ctx, _, err := s.socketViewContext(ctx, stream)
	if err != nil {
		refusal := liveRefusal(sub, apicode.InternalError.V1Name(), "the subscription could not read the projects its caller sees")
		return nil, &refusal
	}
	return s.startAgentSubscription(ctx, stream, sub, sessionID), nil
}

func (s *server) startAgentSubscription(ctx context.Context, stream liveStreamer, sub string, sessionID string) liveSubscription {
	running := runSubscription(ctx, func(ctx context.Context) { s.relayAgentConversation(ctx, stream, sub, sessionID) })
	running.agentExit = &s.natsExit
	return running
}

func (s *server) relayAgentConversation(ctx context.Context, stream liveStreamer, sub, sessionID string) {
	reader := socketAgentReader{server: s, stream: stream, session: sessionID, ctx: ctx}
	allowed, err := reader.refresh(ctx)
	if err != nil {
		s.endAgentAfterFailure(ctx, stream, sub, "check access to the session's conversation", err)
		return
	}
	if !allowed {
		reader.withheld(ctx, sub)
		return
	}
	source := s.deps.AgentStream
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
		s.endAgentAfterFailure(ctx, stream, sub, "subscribe to the session's frames", err)
		return
	}
	var stopRelayOnce sync.Once
	stopRelay := func() { stopRelayOnce.Do(unsubscribe) }
	defer stopRelay()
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
	clk := s.clock()
	var wire agentFrameWire
	send := func(event string, data []byte) bool {
		frame := liveAgentFrame(sub, event, data)
		if event == agentEventFrame {
			frame.Data, frame.timing = wire.prepare(data)
		} else if !json.Valid(data) {
			frame.Data = nil
		}
		if frame.Data == nil {
			skipped++
			return true
		}
		return reader.send(ctx, frame) == nil
	}
	replay := s.replayAgentStream(reader.ctx, source, sessionID)
	allowed, err = reader.refresh(ctx)
	if err != nil {
		stopRelay()
		s.endAgentAfterFailure(ctx, stream, sub, "check access to the session's replay", err)
		return
	}
	if !allowed {
		stopRelay()
		_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
		return
	}
	state := replay.state
	if !send(agentEventResponder, responderEvent(state != replayNoResponder)) {
		return
	}
	if len(replay.frame) > 0 && !send(agentEventReplay, replay.frame) {
		return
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
	answer := func(reply agentStreamReplay) bool {
		switch {
		case state == replayUnanswered && reply.state == replayNoResponder:
			_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
			return false
		case reply.state <= state:
			return true
		}
		if state == replayNoResponder && !send(agentEventResponder, responderEvent(true)) {
			return false
		}
		state = reply.state
		return len(reply.frame) == 0 || send(agentEventReplay, reply.frame)
	}
	type retryReply struct {
		replay agentStreamReplay
		err    error
	}
	var retryCtx context.Context
	var replies chan retryReply
	if state != replayAnswered {
		var cancelRetry context.CancelFunc
		retryCtx, cancelRetry = context.WithCancel(ctx)
		defer cancelRetry()
		replies = make(chan retryReply, 1)
	}
	rearm := clock.NewTicker(clk, agentStreamWatchInterval, false)
	defer rearm.Stop()
	for {
		var frames []agentstream.Frame
		var size int
		var reply retryReply
		var gotReply bool
		wake := queue.wake
		if state == replayUnanswered {
			wake = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-reader.epoch:
			allowed, err := reader.refresh(ctx)
			if err != nil {
				stopRelay()
				s.endAgentAfterFailure(ctx, stream, sub, "renew the socket's access to the session", err)
				return
			}
			if !allowed {
				stopRelay()
				_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
				return
			}
			continue
		case <-queue.overflow:
		case <-lost:
		case <-dropped:
		case <-wake:
			frames, size = queue.take()
		case reply = <-replies:
			gotReply = true
		case <-rearm.C():
			rearm.Took()
			if endedBy() != "" {
				break
			}
			allowed, err := reader.refresh(ctx)
			if err != nil {
				stopRelay()
				s.endAgentAfterFailure(ctx, stream, sub, "renew the socket's access before re-arm", err)
				return
			}
			if !allowed {
				stopRelay()
				_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
				return
			}
			if err := source.Watch(sessionID); err != nil {
				stopRelay()
				s.endAgentAfterFailure(ctx, stream, sub, "re-arm the session", err)
				return
			}
			if state == replayAnswered {
				rearm.Next()
			} else {
				go func(out chan<- retryReply) {
					readerCtx, _, err := s.socketViewContext(retryCtx, stream)
					if err != nil {
						out <- retryReply{err: err}
						return
					}
					out <- retryReply{replay: s.replayAgentStream(readerCtx, source, sessionID)}
				}(replies)
			}
			continue
		}
		if reason := endedBy(); reason != "" {
			_ = stream.SendWait(ctx, liveEnded(sub, reason))
			return
		}
		if gotReply {
			if reply.err != nil {
				stopRelay()
				s.endAgentAfterFailure(ctx, stream, sub, "renew the socket's reader before replay", reply.err)
				return
			}
			allowed, err := reader.refresh(ctx)
			if err != nil {
				stopRelay()
				s.endAgentAfterFailure(ctx, stream, sub, "check access to the session's replay", err)
				return
			}
			if !allowed {
				stopRelay()
				_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
				return
			}
			if !answer(reply.replay) {
				return
			}
			rearm.Next()
			continue
		}
		allowed, err := reader.refresh(ctx)
		if err != nil {
			queue.release(size)
			stopRelay()
			s.endAgentAfterFailure(ctx, stream, sub, "check access to the session's frames", err)
			return
		}
		if !allowed {
			queue.release(size)
			stopRelay()
			_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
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

func (s *server) endAgentAfterFailure(ctx context.Context, stream liveStreamer, sub, what string, err error) {
	if ctx.Err() != nil {
		return
	}
	s.log().Warn("dispatch: an agent view could not "+what+"; it ends, and its page subscribes again", "error", err)
	if s.clock().Sleep(ctx, agentStreamRetry) != nil {
		return
	}
	_ = stream.SendWait(ctx, liveEnded(sub, liveEndedDropped))
}

func liveAgentFrame(sub, event string, data []byte) LiveAgentFrame {
	return LiveAgentFrame{Type: "agent", Sub: sub, Event: event, Data: data}
}

type agentFrameWire struct {
	reader  bytes.Buffer
	decoder jsontext.Decoder
}

type agentFrameTiming struct {
	publishedAt int64
	closing     int
}

const maxEpochMillis = 1<<53 - 1

func (w *agentFrameWire) prepare(data []byte) ([]byte, agentFrameTiming) {
	w.reader = *bytes.NewBuffer(data)
	d := &w.decoder
	d.Reset(&w.reader, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	defer func() {
		w.reader = bytes.Buffer{}
		d.Reset(&w.reader)
	}()
	if d.PeekKind() != '{' {
		if json.Valid(data) {
			return data, agentFrameTiming{}
		}
		return nil, agentFrameTiming{}
	}
	if _, err := d.ReadToken(); err != nil {
		return nil, agentFrameTiming{}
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
			return nil, agentFrameTiming{}
		}
		name := key.String()
		if name == "kind" && d.PeekKind() == '"' {
			kind, err := d.ReadToken()
			if err != nil {
				return nil, agentFrameTiming{}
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
			return nil, agentFrameTiming{}
		}
		switch name {
		case "kind":
			output = false
		case "publishedAt":
			if !hasPublishedAt && len(value) <= 16 {
				if at, err := strconv.ParseInt(string(value), 10, 64); err == nil && at >= 0 && at <= maxEpochMillis {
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
		return nil, agentFrameTiming{}
	}
	closing := int(d.InputOffset()) - 1
	if len(bytes.Trim(data[closing+1:], " \t\r\n")) != 0 {
		return nil, agentFrameTiming{}
	}
	if !output {
		publishedAt = -1
	}
	if len(relayFields) == 0 {
		if publishedAt < 0 {
			return data, agentFrameTiming{}
		}
		return data, agentFrameTiming{publishedAt: publishedAt, closing: closing}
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
	timing := agentFrameTiming{}
	if publishedAt >= 0 {
		timing = agentFrameTiming{publishedAt: publishedAt, closing: len(clean)}
	}
	return append(clean, data[closing:]...), timing
}

func (t agentFrameTiming) relay(data []byte, at time.Time) ([]byte, int64, bool) {
	relayedAt := at.UnixMilli()
	if relayedAt < 0 || relayedAt > maxEpochMillis {
		return data, 0, false
	}
	const member = `,"relayedAt":`
	stamped := make([]byte, 0, len(data)+len(member)+16)
	stamped = append(stamped, data[:t.closing]...)
	stamped = append(stamped, member...)
	stamped = strconv.AppendInt(stamped, relayedAt, 10)
	return append(stamped, data[t.closing:]...), relayedAt - t.publishedAt, relayedAt >= t.publishedAt
}
