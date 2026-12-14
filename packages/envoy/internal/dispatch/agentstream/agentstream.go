// Package agentstream relays a live agent session's own conversation — its turns, tool calls and
// streamed output — from the session to a human watching it in Dispatch (LEGION-232).
//
// Nothing here is stored. A frame is forwarded to whoever has the session open and then
// forgotten: no database row, no file, and no log line carrying a frame body. Tool output can
// hold anything the tool printed, secrets included, so the relay treats every frame as opaque
// bytes it never reads into and never records. The transport is core NATS on a subject family
// the notification stream does not capture, so the bus retains nothing either. That has a cost:
// a frame a session publishes while Dispatch's connection to the sessions is down is gone, and
// nats.go's reconnect resumes a subscription with no word of what it missed. So a source says
// when its connection is lost (Source.Disconnected), and the relay ends every view that was open
// then rather than stitching the gap into it (api/live_agent.go).
package agentstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Frame is one frame exactly as the session published it. Its shape belongs to the session and
// the dashboard (packages/contracts/src/agent-stream.ts); the relay never parses it. A nil Frame
// is reserved where frames are delivered (Subscribe below): it is the relay ending a viewer's
// subscription (api/live_agent.go), which Memory.Drop alone produces, and no source publishes one
// as a session's own output. A lost connection is no nil frame: it closes Disconnected's channel.
// Replay's nil is a different answer, an empty history.
type Frame []byte

// controlReplay asks a session for the history it can still replay; controlWatch tells it a
// viewer is attached, which is what licenses it to publish at all. Both mirror
// AgentStreamControlMessage in packages/contracts/src/agent-stream.ts.
const (
	controlReplay = `{"v":1,"type":"replay"}`
	controlWatch  = `{"v":1,"type":"watch"}`
)

// Source is where a viewer's frames come from.
type Source interface {
	// Subscribe delivers each frame the session publishes until stop is called. deliver runs on
	// the transport's own goroutine and must not block.
	Subscribe(sessionID string, deliver func(Frame)) (stop func(), err error)
	// Replay asks the session for what it can still replay. A session answering with nothing
	// returns a nil frame and no error: an empty history is an answer. A session with nobody
	// listening on its control subject returns ErrNoResponder, which is a different statement
	// and the only thing that tells a session that cannot stream from one that has not spoken
	// yet - every plugin release that can stream answers, and none that cannot does. A session
	// that does not answer before ctx ends returns an error matching ctx.Err(), which is no answer
	// at all.
	Replay(ctx context.Context, sessionID string) (Frame, error)
	// History asks for an older page without attaching a viewer. It returns the session's
	// reply verbatim, ErrNoResponder if nobody is listening, or ctx.Err() if the wait ends.
	History(ctx context.Context, sessionID, before string) (Frame, error)
	// Interrupt asks the session to stop exactly turnID. It does not arm a viewer.
	// send bounds starting publication; reply bounds receiving an answer once published.
	// The caller must wait separately on send.Done: a transport call can hold the worker
	// past either deadline.
	Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error)
	// Watch tells the session a viewer is attached. A session hears nothing for long enough
	// stops publishing, so a viewer that stays open keeps calling it.
	Watch(sessionID string) error
	// Disconnected is closed at the next loss of the source's connection to the sessions. From
	// the loss until the source has subscribed again on a new connection, a frame a session
	// publishes reaches no subscription, so a viewer subscribed before the loss has lost frames
	// its subscription never brings back. A caller takes the channel before it subscribes, so a
	// loss between the two closes the channel it holds. A loss closes every channel handed out
	// before the source learnt of it, and a later call returns a fresh one, unless the connection
	// is closed for good, when every later call returns a closed channel. A source with no
	// connection to lose returns a channel that never closes, such as nil, which a select never
	// picks.
	Disconnected() <-chan struct{}
}

// ErrNoResponder means nobody subscribed to the session's control subject.
var ErrNoResponder = errors.New("agent stream: no responder on the session's control subject")

// ErrNoAnswer means the send or reply deadline passed without an answer.
var ErrNoAnswer = errors.New("agent stream: no interrupt answer before the deadline")

// ValidTurnID applies the same nonempty code-point limit as the session's wire parser.
func ValidTurnID(turnID string) bool {
	return turnID != "" && utf8.RuneCountInString(turnID) <= contracts.AgentStreamTurnIDChars
}

type StopOutcome string

const (
	Stopped       StopOutcome = "stopped"
	NothingToStop StopOutcome = "nothing_to_stop"
	CannotStop    StopOutcome = "cannot_stop"
)

type InterruptAnswer struct {
	Outcome   StopOutcome
	Withdrawn []string
	// WithdrawnAttempts is parallel to Withdrawn: its i-th number is the attempt of the i-th
	// message the session withdrew, or 0 where the answer's entry is null, an attempt the session
	// does not know; no attempt is 0. It is nil for an answer that names no attempt, as a plugin
	// built before the field answers. Dispatch withdraws each message's newest attempt to the
	// session at the press for an entry of 0 and for every message of a nil list
	// (api.recordWithdrawals).
	WithdrawnAttempts []int32
	// InterruptUnanswered marks a stopped answer whose host never answered the stop's interrupt:
	// the turn may still run. It is display only.
	InterruptUnanswered bool
	Reason              string
}

// ParseInterruptAnswer mirrors the variant and field-presence rules of
// parseAgentStreamInterruptAnswer in packages/contracts/src/agent-stream.ts. In particular a
// forbidden field may not even be null. Other fields are extensions.
//
// withdrawn_attempts is optional on a stopped answer and forbidden on the other two. Where it is
// present it holds one entry for each id of withdrawn, in the same order: a whole number from 1 to
// the most message_deliveries.attempt (an integer column) holds, or null for a withdrawal whose
// attempt the session does not know; any other value makes the answer unreadable. A Dispatch
// built before the field reads it as an extension and withdraws each message's newest attempt, so
// a plugin that sends it still works against that server. interrupt_unanswered, only ever true,
// follows the same presence rule.
func ParseInterruptAnswer(frame Frame) (InterruptAnswer, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frame, &fields); err != nil {
		return InterruptAnswer{}, false
	}
	var version float64
	var answer InterruptAnswer
	if json.Unmarshal(fields["v"], &version) != nil || version != contracts.AgentStreamProtocol ||
		json.Unmarshal(fields["outcome"], &answer.Outcome) != nil {
		return InterruptAnswer{}, false
	}
	reason, hasReason := fields["reason"]
	withdrawn, hasWithdrawn := fields["withdrawn"]
	attempts, hasAttempts := fields["withdrawn_attempts"]
	unanswered, hasUnanswered := fields["interrupt_unanswered"]
	switch answer.Outcome {
	case Stopped:
		if hasReason {
			return InterruptAnswer{}, false
		}
		decoder := json.NewDecoder(bytes.NewReader(withdrawn))
		if open, err := decoder.Token(); err != nil || open != json.Delim('[') {
			return InterruptAnswer{}, false
		}
		// The shortest n-element array takes 3*n+1 bytes. Reserve at most the
		// wire limit in one slice, preserving a non-nil [] for an empty array.
		answer.Withdrawn = make([]string, 0, min(len(withdrawn)/3, contracts.AgentStreamWithdrawnMessages))
		for decoder.More() {
			if len(answer.Withdrawn) == contracts.AgentStreamWithdrawnMessages {
				return InterruptAnswer{}, false
			}
			token, err := decoder.Token()
			id, ok := token.(string)
			if err != nil || !ok {
				return InterruptAnswer{}, false
			}
			answer.Withdrawn = append(answer.Withdrawn, id)
		}
		if hasAttempts {
			var ok bool
			if answer.WithdrawnAttempts, ok = parseWithdrawnAttempts(attempts, len(answer.Withdrawn)); !ok {
				return InterruptAnswer{}, false
			}
		}
		if hasUnanswered {
			if json.Unmarshal(unanswered, &answer.InterruptUnanswered) != nil || !answer.InterruptUnanswered {
				return InterruptAnswer{}, false
			}
		}
	case NothingToStop:
		if hasReason || hasWithdrawn || hasAttempts || hasUnanswered {
			return InterruptAnswer{}, false
		}
	case CannotStop:
		if hasWithdrawn || hasAttempts || hasUnanswered || json.Unmarshal(reason, &answer.Reason) != nil || answer.Reason == "" ||
			utf8.RuneCountInString(answer.Reason) > contracts.AgentStreamStopReasonChars {
			return InterruptAnswer{}, false
		}
	default:
		return InterruptAnswer{}, false
	}
	return answer, true
}

// parseWithdrawnAttempts reads a stopped answer's withdrawn_attempts: an array of length entries,
// each a whole number from 1 to contracts.AgentStreamWithdrawnAttemptMax, the most Dispatch's
// integer attempt column holds, or null, which it reads as 0. It reads each number as JSON.parse
// does, a float64, so 1.0 is attempt 1 in both parsers and a number past float64's range is none.
// An empty array is a non-nil slice: it names attempts, which an absent field does not.
func parseWithdrawnAttempts(raw json.RawMessage, length int) ([]int32, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if open, err := decoder.Token(); err != nil || open != json.Delim('[') {
		return nil, false
	}
	attempts := make([]int32, 0, length)
	for decoder.More() {
		if len(attempts) == length {
			return nil, false
		}
		token, err := decoder.Token()
		if err == nil && token == nil {
			attempts = append(attempts, 0)
			continue
		}
		number, ok := token.(float64)
		if err != nil || !ok || number < 1 || number > contracts.AgentStreamWithdrawnAttemptMax || number != math.Trunc(number) {
			return nil, false
		}
		attempts = append(attempts, int32(number))
	}
	if len(attempts) != length {
		return nil, false
	}
	return attempts, true
}

// NATS is the production Source: core NATS, never JetStream.
type NATS struct {
	conn *nats.Conn
}

// NewNATS returns a Source over conn. conn should be a connection of the relay's own (bus.Dial),
// so a viewer's subscription cannot be lost to another component replacing a shared one. It has
// bus follow conn's lives from now on (bus.CurrentLife), so a view finds conn followed already.
func NewNATS(conn *nats.Conn) *NATS {
	bus.CurrentLife(conn)
	return &NATS{conn: conn}
}

// Disconnected is the channel closed when the current life of n's connection ends
// (bus.CurrentLife): nats.go reports the connection reconnecting, disconnected or closed, the last
// also straight from connected, as it closes it for a server error it does not know. Over a
// connection already closed it is closed from the start. nats.go reports a loss before it redials,
// so the channel closes before any frame of the new connection arrives unless the goroutine that
// closes it is not run for that long; a view holding it ends either way.
func (n *NATS) Disconnected() <-chan struct{} {
	return bus.CurrentLife(n.conn)
}

func (n *NATS) Subscribe(sessionID string, deliver func(Frame)) (func(), error) {
	subscription, err := n.conn.Subscribe(contracts.AgentStreamFramesSubject(sessionID), func(message *nats.Msg) {
		// nats.go reuses the message buffer, so the frame is copied before it leaves the callback.
		frame := make(Frame, len(message.Data))
		copy(frame, message.Data)
		deliver(frame)
	})
	if err != nil {
		return nil, fmt.Errorf("subscribe to agent stream: %w", err)
	}
	return func() { _ = subscription.Unsubscribe() }, nil
}

// Replay asks the session for its live transcript.
func (n *NATS) Replay(ctx context.Context, sessionID string) (Frame, error) {
	frame, err := n.controlReply(ctx, sessionID, []byte(controlReplay), false)
	if err != nil {
		return nil, fmt.Errorf("request agent stream replay: %w", err)
	}
	return frame, nil
}

func (n *NATS) History(ctx context.Context, sessionID, before string) (Frame, error) {
	body, err := json.Marshal(struct {
		Version int    `json:"v"`
		Type    string `json:"type"`
		Before  string `json:"before"`
	}{contracts.AgentStreamProtocol, "history", before})
	if err != nil {
		return nil, fmt.Errorf("encode agent stream history: %w", err)
	}
	frame, err := n.controlReply(ctx, sessionID, body, true)
	if err != nil {
		return nil, fmt.Errorf("request agent stream history: %w", err)
	}
	return frame, nil
}

// The NATS connection lock can delay subscription, publication, or cleanup.
// The caller's wait does not depend on those calls.
func (n *NATS) controlReply(ctx context.Context, sessionID string, body []byte, requireConnected bool) (Frame, error) {
	type result struct {
		frame Frame
		err   error
	}
	answers := make(chan result, 1)
	go func() {
		frame, err := n.requestControl(ctx, ctx, sessionID, body, requireConnected)
		answers <- result{frame, err}
	}()
	select {
	case answer := <-answers:
		return answer.frame, answer.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (n *NATS) Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error) {
	// These fields mirror AgentStreamInterrupt in packages/contracts/src/agent-stream.ts.
	body, err := json.Marshal(struct {
		Version int    `json:"v"`
		Type    string `json:"type"`
		TurnID  string `json:"turnId"`
	}{contracts.AgentStreamProtocol, "interrupt", turnID})
	if err != nil {
		return nil, fmt.Errorf("encode agent stream interrupt: %w", err)
	}
	frame, err := n.requestControl(send, reply, sessionID, body, true)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrNoAnswer
	}
	if err != nil {
		return nil, fmt.Errorf("request agent stream interrupt: %w", err)
	}
	return frame, nil
}

// requestControl uses a unique reply subject that names the session (bus.SessionReplySubject).
// A session's scoped grant can publish replies under its own ID, not to nats.go's request inbox
// or another session's reply subject. Shared session and host users can still answer.
func (n *NATS) requestControl(send, receive context.Context, sessionID string, body []byte, requireConnected bool) (Frame, error) {
	if err := send.Err(); err != nil {
		return nil, err
	}
	if requireConnected {
		connected := n.conn.IsConnected()
		if err := send.Err(); err != nil {
			return nil, err
		}
		if !connected {
			return nil, nats.ErrDisconnected
		}
	}
	subject := contracts.AgentStreamControlSubject(sessionID)
	reply := bus.SessionReplySubject(nats.NewInbox(), sessionID)
	replies := make(chan *nats.Msg, nats.RequestChanLen)
	if err := send.Err(); err != nil {
		return nil, err
	}
	subscription, err := n.conn.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, err
	}
	// Unsubscribe takes the connection lock too, even after a reply. Neither the
	// result nor the end of either wait should depend on that cleanup.
	defer func() { go func() { _ = subscription.Unsubscribe() }() }()
	if err := send.Err(); err != nil {
		return nil, err
	}
	// No context can recall an in-flight PublishRequest. Production's bus.Dial
	// does not buffer publishes across reconnects.
	if err := n.conn.PublishRequest(subject, reply, body); err != nil {
		return nil, err
	}
	select {
	case answer := <-replies:
		if err := receive.Err(); err != nil {
			return nil, err
		}
		if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
			return nil, ErrNoResponder
		}
		return answer.Data, nil
	case <-receive.Done():
		return nil, receive.Err()
	}
}

func (n *NATS) Watch(sessionID string) error {
	if err := n.conn.Publish(contracts.AgentStreamControlSubject(sessionID), []byte(controlWatch)); err != nil {
		return fmt.Errorf("publish agent stream watch: %w", err)
	}
	return nil
}
