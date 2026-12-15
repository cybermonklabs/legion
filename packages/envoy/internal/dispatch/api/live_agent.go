package api

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
// a viewer is attached, since a session publishes only while one is, and asks for the replay. None
// of it runs on the socket's read loop: the first replay's wait of up to agentStreamReplayTimeout
// and every re-arm run on the subscription's own goroutine, and a re-arm's replay request on one
// of its own, so the socket's read loop never waits on a session, and the subscription's goroutine
// never waits on a re-arm's request.
//
// A session that answers no replay request in time gets none of its frames to the page until it
// answers a re-arm's request: the page marks a gap before a frame that comes ahead of any replay,
// but can load that gap only from the cursor a replay gives, so the replay goes first. Its view
// shows no new record until then: the first re-arm comes agentStreamWatchInterval after the first
// replay's wait ends, so that is at least agentStreamWatchInterval after the open, and one interval
// more for each re-arm the session misses. Should such a session stop listening instead, the view
// ends (behind), and the one the page opens again is told that nobody answers.
//
// A viewer that cannot keep up ends its subscription (behind) rather than losing a frame. The relay
// reads only the timing fields and kind, so it cannot tell a superseded snapshot from the settled
// frame of an earlier message. Dropping the wrong one leaves a tool call reading "running…" until
// the page reloads. Ending costs the page a subscribe, which rebuilds from the session's own replay.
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
// the subscription is stopped: the responder verdict first, then any initial replay, then the
// session's live frames, the verdict again should nobody answering turn to somebody, and any later
// replay; a view whose session answered no replay request in time sends no live frame before a
// later replay. It ends the view with an ended frame should the view fall behind, Dispatch's
// connection to the sessions be lost, the session stop listening while the view holds its frames
// for a replay, the socket's sight move, or its caller no longer read the session or come to read
// one it could not (behind), or should the relay drop the viewer or fail it (dropped).
func (s *server) startAgentSubscription(ctx context.Context, stream liveStreamer, sub string, sessionID string) liveSubscription {
	running := runSubscription(ctx, func(ctx context.Context) { s.relayAgentConversation(ctx, stream, sub, sessionID) })
	running.agentExit = &s.natsExit
	return running
}

// relayAgentConversation is one agent subscription's whole life: it returns once the subscription
// has ended, on its own or because ctx did.
//
// A session whose conversation the caller may not read (agentSessionHidden) answers as one nobody
// holds, and is sent no subscribe, watch or replay request (answerHiddenAgentView). The view
// relays the session's raw transcript, and a write that ties the session to a project the caller
// does not see commits before the session publishes the frame after it, so the rule is asked
// again, under the viewer the socket holds then, before what the session answered a replay request
// is sent, before each batch of its frames and before each re-arm. A session the caller may no
// longer read ends the view (behind), and so does a move of the socket's sight; the page subscribes
// again and is answered as above.
func (s *server) relayAgentConversation(ctx context.Context, stream liveStreamer, sub, sessionID string) {
	source := s.deps.AgentStream
	sight := sightOf(stream)
	// lost closes once Dispatch's connection to the sessions is lost, and with it every frame a
	// session publishes until nats.go has subscribed again. It is taken before anything else, so a
	// loss before the subscribe ends the view too, and a hidden session's view ends at a loss as the
	// view of a session nobody answers for does.
	lost := source.Disconnected()
	hidden, err := s.agentSessionHidden(ctx, sight.Viewer(), sessionID)
	if err != nil {
		s.endAgentAfterFailure(ctx, stream, sub, "read whether the caller sees the session", err)
		return
	}
	if hidden {
		s.answerHiddenAgentView(ctx, stream, sub, sessionID, sight, lost)
		return
	}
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
	clk := s.clock()
	var wire agentFrameWire
	// Count and skip invalid JSON here rather than letting it close the socket's writer. For live
	// output, prepare the stamp here but take the relay time only once the writer is ready.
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
		return stream.SendWait(ctx, frame) == nil
	}
	// endBehind ends the view (behind), letting go of the session's frames before the page hears
	// of the end; it is always false.
	endBehind := func() bool {
		stopRelay()
		_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
		return false
	}
	// stillReads asks the rule again under the viewer the socket holds now and reports whether the
	// view goes on: a move of the socket's sight, a session the caller may no longer read and a
	// failed read each end it.
	stillReads := func() bool {
		if sight.hasMoved() {
			return endBehind()
		}
		hidden, err := s.agentSessionHidden(ctx, sight.Viewer(), sessionID)
		if err != nil {
			stopRelay()
			s.endAgentAfterFailure(ctx, stream, sub, "read whether the caller still sees the session", err)
			return false
		}
		return !hidden || endBehind()
	}
	// The session's answer to a replay request says whether anyone is listening on its control
	// subject, which says whether it can stream at all - every plugin release that can answers, and
	// one that predates the live view never does - and carries the history the session can still
	// replay. A session that answers with nothing has simply not spoken yet.
	//
	// state is the best answer the session has given a replay request, and the one fact the view
	// keeps of it. The page's verdict is whether anyone answers (state above replayNoResponder): the
	// view reports its first verdict and a change from nobody answering to somebody, and ends a held
	// view whose session stops listening (answer). A view whose session has answered no request in
	// time (replayUnanswered) holds the session's frames back from the page until it does: such a
	// session may have published frames this view never got - the page opened it again after a drop
	// of the connection, or after the view before it fell behind - and the page marks a gap before a
	// frame that comes ahead of any replay, but can load the turns missing there only from the
	// cursor a replay gives. The view cannot tell such an open from a first one, so it holds the
	// frames of each. A session nobody answers for holds nothing back: what it publishes reaches the
	// page as it comes, and its first answer at a re-arm replays its history all the same.
	replay := s.replayAgentStream(ctx, source, sessionID)
	state := replay.state
	if !stillReads() || !send(agentEventResponder, responderEvent(state != replayNoResponder)) {
		return
	}
	if len(replay.frame) > 0 && !send(agentEventReplay, replay.frame) {
		return
	}

	// endedBy is why the view has ended, or "": it fell past its budget and lost a frame, or its
	// frames were lost with Dispatch's connection to the sessions (behind); or the relay dropped it
	// (dropped). The view ends more ways that are not read here: a held view whose session stops
	// listening ends behind (answer), and so does one whose sight moved or whose caller may no
	// longer read the session (stillReads), and one whose relay call fails ends dropped
	// (endAgentAfterFailure).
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
	// answer takes the reply to a re-arm's replay request. The session was not on its control
	// subject when this viewer arrived, or did not answer in time. It may now - a session restarted
	// onto a plugin that streams, a slow one, or one whose connection came back - and its first
	// answer delivers its history without the page subscribing again, and then whatever the view
	// held. It is false once the view has ended.
	answer := func(reply agentStreamReplay) bool {
		switch {
		case state == replayUnanswered && reply.state == replayNoResponder:
			// The session of a held view stopped listening: the frames it held have no replay to
			// stand behind, and the page still reads the session as answering. The view ends, as
			// one that lost frames does (behind), and the one the page opens again is told at its
			// open that nobody answers, which the page shows above the turns it kept.
			_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
			return false
		case reply.state <= state:
			return true
		}
		if !stillReads() {
			return false
		}
		// Short of that end, the verdict changes only from nobody answering to somebody.
		if state == replayNoResponder && !send(agentEventResponder, responderEvent(true)) {
			return false
		}
		state = reply.state
		return len(reply.frame) == 0 || send(agentEventReplay, reply.frame)
	}
	// Until the session has answered, a re-arm asks again for its replay on a goroutine of its own,
	// and the loop takes the reply from replies. While the request waits the loop goes on serving
	// the view's queue (unless it holds it), its ends and its context. The next re-arm is armed only
	// once the loop has the reply, so no second request is ever in flight.
	var retryCtx context.Context
	var replies chan agentStreamReplay
	if state != replayAnswered {
		var cancelRetry context.CancelFunc
		retryCtx, cancelRetry = context.WithCancel(ctx)
		defer cancelRetry()
		replies = make(chan agentStreamReplay, 1)
	}
	// The re-arm runs every agentStreamWatchInterval on the server's clock, so the session hears
	// from this viewer.
	rearm := clock.NewTicker(clk, agentStreamWatchInterval, false)
	defer rearm.Stop()
	for {
		var frames []agentstream.Frame
		var size int
		var reply agentStreamReplay
		var gotReply bool
		// A held view takes no frame from its queue until the session answers: the push that queued
		// one left the wake set, so the first loop after the answer sends them, behind the replay.
		wake := queue.wake
		if state == replayUnanswered {
			wake = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-sight.moved:
			endBehind()
			return
		case <-queue.overflow:
		case <-lost:
		case <-dropped:
		case <-wake:
			frames, size = queue.take()
		case reply = <-replies:
			gotReply = true
		case <-rearm.C():
			rearm.Took()
			// A view that has already ended re-arms nothing and ends below, for its own reason: a
			// watch over a lost connection would fail and end it dropped instead of behind.
			if endedBy() != "" {
				break
			}
			if !stillReads() {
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
				go func(out chan<- agentStreamReplay) {
					out <- s.replayAgentStream(retryCtx, source, sessionID)
				}(replies)
			}
			continue
		}
		// A frame or a reply goes only while nothing has ended the view: sending what was queued
		// after the frame the budget or the lost connection lost would stitch a gap into the middle
		// of the conversation, and the page's subscribe replays it whole, which is the honest answer.
		if reason := endedBy(); reason != "" {
			_ = stream.SendWait(ctx, liveEnded(sub, reason))
			return
		}
		if gotReply {
			if !answer(reply) {
				return
			}
			rearm.Next()
			continue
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

// answerHiddenAgentView answers sub's view of a session its caller may not read as the view of a
// session nobody answers for: the no-responder verdict and nothing after it. It asks the rule again
// at each re-arm, every agentStreamWatchInterval on the server's clock, and ends the view (behind)
// once the caller may read the session, so the page subscribes again and is relayed it; a move of
// the socket's sight and a loss of Dispatch's connection to the sessions (lost) end it too, the
// loss as it ends the view of a session nobody answers for.
func (s *server) answerHiddenAgentView(ctx context.Context, stream liveStreamer, sub, sessionID string, sight liveSight, lost <-chan struct{}) {
	if stream.SendWait(ctx, liveAgentFrame(sub, agentEventResponder, responderEvent(false))) != nil {
		return
	}
	recheck := clock.NewTicker(s.clock(), agentStreamWatchInterval, false)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sight.moved:
		case <-lost:
		case <-recheck.C():
			recheck.Took()
			hidden, err := s.agentSessionHidden(ctx, sight.Viewer(), sessionID)
			if err != nil {
				s.endAgentAfterFailure(ctx, stream, sub, "read whether the caller sees the session", err)
				return
			}
			if hidden {
				recheck.Next()
				continue
			}
		}
		_ = stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
		return
	}
}

// agentSessionHidden reports whether viewer may not read session's conversation
// (access.SessionContentClause), the rule of a session's transcript, whose tool results hold
// whatever the session read. A viewer that sees every row, and the session's own, read it with no
// statement.
func (s *server) agentSessionHidden(ctx context.Context, viewer model.Viewer, session string) (bool, error) {
	if viewerSeesEveryRow(viewer) || viewer.Session != "" && viewer.Session == session {
		return false, nil
	}
	var visible bool
	if err := s.deps.Store.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.SessionContentClause("$1::text", "$2"),
		session, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		return false, fmt.Errorf("read whether the caller sees session %s: %w", session, err)
	}
	return !visible, nil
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
	s.log().Warn("dispatch: an agent view could not "+what+"; it ends, and its page subscribes again", "error", err)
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

// agentFrameWire reuses a decoder for one subscription. The decoder reads directly from
// a bytes.Buffer over the frame; it does not decode or copy the output and unknown fields.
type agentFrameWire struct {
	reader  bytes.Buffer
	decoder jsontext.Decoder
}

// agentFrameTiming is the publish stamp and the offset of the JSON object's closing brace. A
// zero offset means this frame has no usable stamp.
type agentFrameTiming struct {
	publishedAt int64
	closing     int
}

const maxEpochMillis = 1<<53 - 1 // largest integer JavaScript can represent exactly

// prepare returns the JSON to send (nil for invalid JSON), with any forged relay stamp removed,
// and the metadata the writer needs to stamp a live output frame without decoding it again.
func (w *agentFrameWire) prepare(data []byte) ([]byte, agentFrameTiming) {
	w.reader = *bytes.NewBuffer(data)
	d := &w.decoder
	d.Reset(&w.reader, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	defer func() {
		// A subscription may go idle after a frame. Do not keep its bytes in the decoder.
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
			// The sender cannot supply Dispatch's time. Join adjacent members into one cut.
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
			// The removed prefix had no leading comma, so cut the one before the next member.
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

// relay stamps the actual relay time even when the publisher's wall clock is ahead. A negative
// publish-to-relay duration never enters the histogram.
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
