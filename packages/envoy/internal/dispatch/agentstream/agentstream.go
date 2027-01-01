package agentstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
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
	Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error)
	Watch(sessionID string) error
	Disconnected(sessionID string) <-chan struct{}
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

type admittedWork struct {
	mu      sync.Mutex
	stopped bool
	running sync.WaitGroup
}

func (w *admittedWork) begin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return false
	}
	w.running.Add(1)
	return true
}

func (w *admittedWork) start(work func()) bool {
	if !w.begin() {
		return false
	}
	go func() {
		defer w.running.Done()
		work()
	}()
	return true
}

func (w *admittedWork) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
}

func (w *admittedWork) wait() { w.running.Wait() }

type NATS struct {
	conn          *nats.Conn
	work          admittedWork
	cleanup       sync.WaitGroup
	closeOnce     sync.Once
	transportOnce sync.Once
	stopOnce      sync.Once
	closed        chan struct{}

	exitMu       sync.Mutex
	exitTimer    *time.Timer
	exitDone     chan struct{}
	exitFinished bool
}

// NewNATS returns before it follows conn's life: nats.go holds a connection's lock while it dials, so a
// server that answers nothing would hold the caller for the whole connect timeout.
func NewNATS(conn *nats.Conn) *NATS {
	n := &NATS{conn: conn, closed: make(chan struct{})}
	n.work.start(func() { bus.CurrentLife(conn) })
	return n
}

// ArmExit schedules terminal transport shutdown at the first nonzero deadline.
// Until that deadline, requests and healthy closure retain their ordinary behavior.
func (n *NATS) ArmExit(by time.Time) {
	if by.IsZero() {
		return
	}
	n.exitMu.Lock()
	defer n.exitMu.Unlock()
	if n.exitFinished || n.exitTimer != nil {
		return
	}
	done := make(chan struct{})
	n.exitDone = done
	n.exitTimer = time.AfterFunc(time.Until(by), func() {
		defer close(done)
		n.stop()
		bus.Sever(n.conn)
	})
}

// CloseTransport stops new source work and closes its dedicated connection.
// Close must still join the source-owned work and cleanup.
func (n *NATS) CloseTransport() {
	n.transportOnce.Do(func() {
		n.stop()
		n.conn.Close()
	})
}

// Close gracefully closes the dedicated connection and joins its source-owned work.
// ArmExit must precede Close when a stalled transport needs a bounded exit.
func (n *NATS) Close() {
	n.closeOnce.Do(func() {
		n.CloseTransport()
		n.work.wait()
		n.cleanup.Wait()
		n.exitMu.Lock()
		n.exitFinished = true
		timer, done := n.exitTimer, n.exitDone
		n.exitMu.Unlock()
		if timer != nil && !timer.Stop() {
			<-done
		}
	})
}

func (n *NATS) stop() {
	n.stopOnce.Do(func() {
		n.work.stop()
		close(n.closed)
	})
}

func (n *NATS) Disconnected(string) <-chan struct{} {
	return bus.CurrentLife(n.conn)
}

func (n *NATS) Subscribe(sessionID string, deliver func(Frame)) (func(), error) {
	frames := make(chan Frame)
	delivered := make(chan struct{})
	closed := make(chan struct{})
	finished := make(chan struct{})
	if !n.work.start(func() {
		defer close(finished)
		for {
			select {
			case frame := <-frames:
				deliver(frame)
				delivered <- struct{}{}
			case <-closed:
				return
			}
		}
	}) {
		return nil, nats.ErrConnectionClosed
	}
	subscription, err := n.conn.Subscribe(contracts.AgentStreamFramesSubject(sessionID), func(message *nats.Msg) {
		frame := make(Frame, len(message.Data))
		copy(frame, message.Data)
		frames <- frame
		<-delivered
	})
	if err != nil {
		close(closed)
		<-finished
		return nil, fmt.Errorf("subscribe to agent stream: %w", err)
	}
	subscription.SetClosedHandler(func(string) { close(closed) })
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
	if !n.work.start(func() {
		frame, err := n.requestControl(ctx, ctx, sessionID, body, requireConnected)
		answers <- result{frame, err}
	}) {
		return nil, nats.ErrConnectionClosed
	}
	select {
	case answer := <-answers:
		return answer.frame, answer.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (n *NATS) Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error) {
	if !n.work.begin() {
		return nil, nats.ErrConnectionClosed
	}
	defer n.work.running.Done()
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
	case <-n.closed:
		return nil, nats.ErrConnectionClosed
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
	stop = func() { n.cleanup.Go(func() { _ = subscription.Unsubscribe() }) }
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

func (n *NATS) Watch(sessionID string) error {
	if !n.work.begin() {
		return nats.ErrConnectionClosed
	}
	defer n.work.running.Done()
	if err := n.conn.Publish(contracts.AgentStreamControlSubject(sessionID), []byte(controlWatch)); err != nil {
		return fmt.Errorf("publish agent stream watch: %w", err)
	}
	return nil
}
