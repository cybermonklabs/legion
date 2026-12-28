//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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

type Source interface {
	Subscribe(sessionID string, deliver func(Frame)) (stop func(), err error)
	Replay(ctx context.Context, sessionID string, frames []string) (Frame, error)
	History(ctx context.Context, sessionID, before string) (Frame, error)
	Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error)
	Decide(ctx context.Context, sessionID string, decision ApprovalDecision) (Frame, error)
	Watch(sessionID string, approvals bool) error
	Disconnected() <-chan struct{}
}

var ErrNoResponder = errors.New("agent stream: no responder on the session's control subject")

var ErrNoAnswer = errors.New("agent stream: no interrupt answer before the deadline")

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

func NewNATS(conn *nats.Conn) *NATS {
	bus.CurrentLife(conn)
	return &NATS{conn: conn}
}

func (n *NATS) Disconnected() <-chan struct{} {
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

func (n *NATS) Replay(ctx context.Context, sessionID string, frames []string) (Frame, error) {
	body := []byte(controlReplay)
	if len(frames) > 0 {
		var err error
		body, err = json.Marshal(struct {
			Version int      `json:"v"`
			Type    string   `json:"type"`
			Frames  []string `json:"frames"`
		}{contracts.AgentStreamProtocol, "replay", frames})
		if err != nil {
			return nil, fmt.Errorf("encode agent stream replay: %w", err)
		}
	}
	frame, err := n.controlReply(ctx, sessionID, body, false)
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

type ApprovalActor struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type ApprovalDecision struct {
	RequestID string        `json:"requestId"`
	TurnID    string        `json:"turnId"`
	Decision  string        `json:"decision"`
	Reason    string        `json:"reason,omitempty"`
	Actor     ApprovalActor `json:"actor"`
}

func (n *NATS) Decide(ctx context.Context, sessionID string, decision ApprovalDecision) (Frame, error) {
	body, err := json.Marshal(struct {
		Version   int    `json:"v"`
		Type      string `json:"type"`
		SessionID string `json:"sessionId"`
		ApprovalDecision
	}{contracts.AgentStreamProtocol, "tool-approval", sessionID, decision})
	if err != nil {
		return nil, fmt.Errorf("encode agent stream decision: %w", err)
	}
	return n.controlReply(ctx, sessionID, body, true)
}

func (n *NATS) Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error) {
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
	defer func() { go func() { _ = subscription.Unsubscribe() }() }()
	if err := send.Err(); err != nil {
		return nil, err
	}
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

func (n *NATS) Watch(sessionID string, approvals bool) error {
	body := controlWatch
	if approvals {
		body = `{"v":1,"type":"watch","approvals":true}`
	}
	if err := n.conn.Publish(contracts.AgentStreamControlSubject(sessionID), []byte(body)); err != nil {
		return fmt.Errorf("publish agent stream watch: %w", err)
	}
	return nil
}
