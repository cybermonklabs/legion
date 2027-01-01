package agentstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type Frame []byte

const (
	controlReplay = `{"v":1,"type":"replay"}`
	controlWatch  = `{"v":1,"type":"watch"}`
)

// Source is what a live view reads. Disconnected closes when frames of the session can have been missed: a
// view asks for it after Subscribe and before its replay, so that the replay covers every earlier loss.
type Source interface {
	Subscribe(sessionID string, deliver func(Frame)) (stop func(), err error)
	Replay(ctx context.Context, sessionID string) (Frame, error)
	History(ctx context.Context, sessionID, before string) (Frame, error)
	Interrupt(send, reply context.Context, sessionID, turnID, writer string) (Frame, error)
	// Set changes the model or the thinking level of the session, in the writer's name. A change that the
	// session refuses answers a *Refused.
	Set(ctx context.Context, sessionID, setting, value, writer string) error
	// TakeBack takes the message at this cursor, and all that came after it, out of the conversation, in the
	// writer's name. The seq is the highest that the writer had. A session that does not do it answers a
	// *Refused.
	TakeBack(ctx context.Context, sessionID, cursor string, seq int64, writer string) ([]string, error)
	Watch(sessionID string) error
	// Connecting tells whether the session is still being connected to, so nobody knows yet whether it answers.
	Connecting(sessionID string) bool
	Disconnected(sessionID string) <-chan struct{}
}

var ErrNoResponder = errors.New("agent stream: no responder on the session's control subject")

// ErrTooManyViews: Dispatch has as many live views open as it can, so nothing was sent to the session.
var ErrTooManyViews = errors.New("agent stream: too many live views are open")

// ErrConnecting: the request ended while Source.Connecting was still true.
var ErrConnecting = errors.New("agent stream: still connecting to the session")

var ErrNoAnswer = errors.New("agent stream: no answer before the deadline")

// The settings that Source.Set changes.
const (
	Model    = "model"
	Thinking = "thinking"
)

// Refused is a session's answer that it does not do what Source.Set or Source.TakeBack asked.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "the session refused the change: " + r.Reason }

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
	Reason    string
}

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
	switch answer.Outcome {
	case Stopped:
		if hasReason {
			return InterruptAnswer{}, false
		}
		decoder := json.NewDecoder(bytes.NewReader(withdrawn))
		if open, err := decoder.Token(); err != nil || open != json.Delim('[') {
			return InterruptAnswer{}, false
		}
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
	case NothingToStop:
		if hasReason || hasWithdrawn {
			return InterruptAnswer{}, false
		}
	case CannotStop:
		if hasWithdrawn || json.Unmarshal(reason, &answer.Reason) != nil || answer.Reason == "" ||
			utf8.RuneCountInString(answer.Reason) > contracts.AgentStreamStopReasonChars {
			return InterruptAnswer{}, false
		}
	default:
		return InterruptAnswer{}, false
	}
	return answer, true
}

type NATS struct {
	conn *nats.Conn
}

// NewNATS returns before it follows conn's life: nats.go holds a connection's lock while it dials, so a
// server that answers nothing would hold the caller for the whole connect timeout.
func NewNATS(conn *nats.Conn) *NATS {
	go bus.CurrentLife(conn)
	return &NATS{conn: conn}
}

func (n *NATS) Disconnected(string) <-chan struct{} {
	return bus.CurrentLife(n.conn)
}

func (n *NATS) Subscribe(sessionID string, deliver func(Frame)) (func(), error) {
	subscription, err := n.conn.Subscribe(contracts.AgentStreamFramesSubject(sessionID), func(message *nats.Msg) {
		frame := make(Frame, len(message.Data))
		copy(frame, message.Data)
		deliver(frame)
	})
	if err != nil {
		return nil, fmt.Errorf("subscribe to agent stream: %w", err)
	}
	return func() { _ = subscription.Unsubscribe() }, nil
}

func (n *NATS) Replay(ctx context.Context, sessionID string) (Frame, error) {
	frame, err := n.controlReply(ctx, sessionID, []byte(controlReplay), false)
	if err != nil {
		return nil, fmt.Errorf("request agent stream replay: %w", err)
	}
	return frame, nil
}

func historyOrder(before string) ([]byte, error) {
	body, err := json.Marshal(struct {
		Version int    `json:"v"`
		Type    string `json:"type"`
		Before  string `json:"before"`
	}{contracts.AgentStreamProtocol, "history", before})
	if err != nil {
		return nil, fmt.Errorf("encode agent stream history: %w", err)
	}
	return body, nil
}

func interruptOrder(turnID string) ([]byte, error) {
	body, err := json.Marshal(struct {
		Version int    `json:"v"`
		Type    string `json:"type"`
		TurnID  string `json:"turnId"`
	}{contracts.AgentStreamProtocol, "interrupt", turnID})
	if err != nil {
		return nil, fmt.Errorf("encode agent stream interrupt: %w", err)
	}
	return body, nil
}

func (n *NATS) History(ctx context.Context, sessionID, before string) (Frame, error) {
	body, err := historyOrder(before)
	if err != nil {
		return nil, err
	}
	frame, err := n.controlReply(ctx, sessionID, body, true)
	if err != nil {
		return nil, fmt.Errorf("request agent stream history: %w", err)
	}
	return frame, nil
}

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

func (n *NATS) Interrupt(send, reply context.Context, sessionID, turnID, _ string) (Frame, error) {
	body, err := interruptOrder(turnID)
	if err != nil {
		return nil, err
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

// Set answers ErrNoResponder: a session with a plugin takes such a change as a message.
func (n *NATS) Set(context.Context, string, string, string, string) error { return ErrNoResponder }

// TakeBack answers ErrNoResponder: no plugin does it.
func (n *NATS) TakeBack(context.Context, string, string, int64, string) ([]string, error) {
	return nil, ErrNoResponder
}

func (n *NATS) requestControl(send, receive context.Context, sessionID string, body []byte, requireConnected bool) (Frame, error) {
	answers, stop, err := n.sendOrder(send, sessionID, bus.SessionReplySubject(nats.NewInbox(), sessionID), body, requireConnected)
	if err != nil {
		return nil, err
	}
	defer stop()
	select {
	case answer := <-answers:
		if err := receive.Err(); err != nil {
			return nil, err
		}
		return readAnswer(answer)
	case <-receive.Done():
		return nil, receive.Err()
	}
}

func (n *NATS) sendOrder(send context.Context, sessionID, reply string, body []byte, requireConnected bool) (answers <-chan *nats.Msg, stop func(), err error) {
	if err := send.Err(); err != nil {
		return nil, nil, err
	}
	if requireConnected {
		connected := n.conn.IsConnected()
		if err := send.Err(); err != nil {
			return nil, nil, err
		}
		if !connected {
			return nil, nil, nats.ErrDisconnected
		}
	}
	replies := make(chan *nats.Msg, nats.RequestChanLen)
	if err := send.Err(); err != nil {
		return nil, nil, err
	}
	subscription, err := n.conn.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, nil, err
	}
	stop = func() { go func() { _ = subscription.Unsubscribe() }() }
	if err := send.Err(); err != nil {
		stop()
		return nil, nil, err
	}
	if err := n.conn.PublishRequest(contracts.AgentStreamControlSubject(sessionID), reply, body); err != nil {
		stop()
		return nil, nil, err
	}
	return replies, stop, nil
}

func readAnswer(answer *nats.Msg) (Frame, error) {
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, ErrNoResponder
	}
	return answer.Data, nil
}

// Connecting is false: a session of this source is asked without a connection of its own.
func (n *NATS) Connecting(string) bool { return false }

func (n *NATS) Watch(sessionID string) error {
	if err := n.conn.Publish(contracts.AgentStreamControlSubject(sessionID), []byte(controlWatch)); err != nil {
		return fmt.Errorf("publish agent stream watch: %w", err)
	}
	return nil
}
