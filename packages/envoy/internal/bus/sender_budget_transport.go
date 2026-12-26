package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// CatchupWriter identifies the canonical shared budget's guarded creates.
const CatchupWriter = "catchup"

// SubjectMessage is a stream message read from its leader, including the stored headers.
type SubjectMessage struct {
	Subject  string
	Header   map[string][]string
	Data     []byte
	Sequence uint64
	Time     time.Time
}

// SubjectWrite is a conditional stream write's subject, headers and data.
type SubjectWrite struct {
	Subject string
	Header  map[string][]string
	Data    []byte
}

// ErrWrongLastSequence identifies a conditional write that lost to a changed subject sequence.
var ErrWrongLastSequence = errors.New("bus: the stream's last sequence is not the one the write names")

// ErrStreamRefused identifies a stream refusal that stored nothing.
var ErrStreamRefused = errors.New("bus: the stream refused the write")

// ErrPublishCarriesMsgID identifies an id forbidden on a conditional budget write.
var ErrPublishCarriesMsgID = errors.New("bus: the write's headers carry a Nats-Msg-Id the operation sets or forbids")

// ErrNoStreamResponder identifies a write whose subject no stream captures.
var ErrNoStreamResponder = errors.New("bus: no stream answers the write's subject")

// SenderBudgetTransport captures one serving attempt's existing storage connection.
// It never dials, reconnects, replaces the connection or creates a store.
type SenderBudgetTransport struct {
	attempt context.Context
	conn    *nats.Conn
}

// NewSenderBudgetTransport binds budget reads, conditional writes and create guards to conn.
// The caller cancels attempt when either role-service connection ends.
func NewSenderBudgetTransport(attempt context.Context, conn *nats.Conn) (*SenderBudgetTransport, error) {
	if attempt == nil || conn == nil {
		return nil, errors.New("bus: a sender budget requires an attempt context and storage connection")
	}
	if conn.Opts.AllowReconnect || conn.Opts.ReconnectBufSize >= 0 {
		return nil, errors.New("bus: sender budget storage requires NoReconnect and ReconnectBufSize(-1)")
	}
	if err := attempt.Err(); err != nil {
		return nil, err
	}
	if !conn.IsConnected() {
		return nil, nats.ErrConnectionClosed
	}
	return &SenderBudgetTransport{attempt: attempt, conn: conn}, nil
}

func (t *SenderBudgetTransport) request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	if err := t.attempt.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !t.conn.IsConnected() {
		return nil, nats.ErrConnectionClosed
	}
	bound, cancel := context.WithCancel(ctx)
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		cancel()
		bound, cancel = context.WithTimeout(ctx, RequestTimeout)
	}
	stop := context.AfterFunc(t.attempt, cancel)
	defer func() { stop(); cancel() }()
	if err := t.attempt.Err(); err != nil {
		return nil, err
	}
	answer, err := RequestConfirmedMsgOnConn(bound, t.conn, msg)
	if err != nil {
		return nil, err
	}
	if err := t.attempt.Err(); err != nil {
		return nil, err
	}
	if answer == nil {
		return nil, errors.New("bus: the budget request returned no answer")
	}
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return answer, nil
}

// RequestWithContext makes the shared create guard's requests on the captured storage connection.
func (t *SenderBudgetTransport) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return t.request(ctx, &nats.Msg{Subject: subject, Data: data})
}

// ConnectedClusterName returns the captured connection's cluster name, empty on an unclustered server.
func (t *SenderBudgetTransport) ConnectedClusterName() string {
	return t.conn.ConnectedClusterName()
}

// LastBySubject reads a budget record with STREAM.MSG.GET, never a direct get.
func (t *SenderBudgetTransport) LastBySubject(ctx context.Context, stream, subject string) (SubjectMessage, error) {
	return senderBudgetLast(ctx, t.request, stream, subject)
}

// PublishIfLastSubjectSequence makes one conditional write through the captured storage connection.
func (t *SenderBudgetTransport) PublishIfLastSubjectSequence(ctx context.Context, stream string, msg SubjectWrite, filter string, last uint64) (uint64, error) {
	return senderBudgetPublish(ctx, t.request, stream, msg, filter, last)
}

// LastBySubject reads the newest message on subject from stream's leader, never a direct get.
func (c *Client) LastBySubject(ctx context.Context, stream, subject string) (SubjectMessage, error) {
	return senderBudgetLast(ctx, c.requestConfirmedMsg, stream, subject)
}

// PublishIfLastSubjectSequence stores msg once, conditional on its subject's last sequence.
// A write carries no message id; the caller resolves an uncertain answer by reading again.
func (c *Client) PublishIfLastSubjectSequence(ctx context.Context, stream string, msg SubjectWrite, filter string, last uint64) (uint64, error) {
	return senderBudgetPublish(ctx, c.requestConfirmedMsg, stream, msg, filter, last)
}

type senderBudgetRequest func(context.Context, *nats.Msg) (*nats.Msg, error)

func senderBudgetLast(ctx context.Context, request senderBudgetRequest, stream, subject string) (SubjectMessage, error) {
	if err := checkName("stream", stream); err != nil {
		return SubjectMessage{}, err
	}
	if err := CheckFilterSubject(subject); err != nil {
		return SubjectMessage{}, err
	}
	body, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return SubjectMessage{}, err
	}
	reply, err := request(ctx, &nats.Msg{Subject: jsAPI("STREAM.MSG.GET", stream), Data: body})
	if err != nil {
		return SubjectMessage{}, err
	}
	var answer struct {
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs"`
			Data     []byte    `json:"data"`
			Time     time.Time `json:"time"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return SubjectMessage{}, fmt.Errorf("bus: decode the stream's answer: %w", err)
	}
	if answer.Error != nil {
		if answer.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return SubjectMessage{}, fmt.Errorf("%w: %w", ErrNoMessage, answer.Error)
		}
		return SubjectMessage{}, answer.Error
	}
	if answer.Message == nil {
		return SubjectMessage{}, errors.New("bus: the stream's answer holds no message")
	}
	stored := answer.Message
	var header nats.Header
	if len(stored.Header) > 0 {
		header, err = nats.DecodeHeadersMsg(stored.Header)
		if err != nil {
			return SubjectMessage{}, fmt.Errorf("bus: decode the headers of the message at %d: %w", stored.Sequence, err)
		}
	}
	return SubjectMessage{Subject: stored.Subject, Header: header, Data: stored.Data, Sequence: stored.Sequence, Time: stored.Time}, nil
}

func senderBudgetPublish(ctx context.Context, request senderBudgetRequest, stream string, msg SubjectWrite, filter string, last uint64) (uint64, error) {
	if _, held := msg.Header[jetstream.MsgIDHeader]; held {
		return 0, ErrPublishCarriesMsgID
	}
	if err := checkName("stream", stream); err != nil {
		return 0, err
	}
	if err := checkSubject(msg.Subject); err != nil {
		return 0, err
	}
	header := nats.Header(maps.Clone(msg.Header))
	if header == nil {
		header = nats.Header{}
	}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(last, 10))
	if filter == "" {
		delete(header, jetstream.ExpectedLastSubjSeqSubjHeader)
	} else {
		if err := CheckFilterSubject(filter); err != nil {
			return 0, err
		}
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, filter)
	}
	live := ctx.Err() == nil
	reply, err := request(ctx, &nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data})
	if errors.Is(err, nats.ErrNoResponders) {
		return 0, fmt.Errorf("%w: %w", ErrNoStreamResponder, err)
	}
	if err != nil {
		return 0, unacknowledged(err, live && sendUnanswered(err))
	}
	var answer struct {
		Stream    string              `json:"stream"`
		Sequence  uint64              `json:"seq"`
		Duplicate bool                `json:"duplicate"`
		Error     *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return 0, unacknowledged(fmt.Errorf("bus: decode the stream's answer: %w", err), true)
	}
	if answer.Error != nil {
		if answer.Error.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || answer.Error.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant {
			return 0, fmt.Errorf("%w: %w", ErrWrongLastSequence, answer.Error)
		}
		return 0, fmt.Errorf("%w: %w", ErrStreamRefused, answer.Error)
	}
	if answer.Stream == "" || answer.Sequence == 0 {
		return 0, unacknowledged(errors.New("bus: the stream's answer names no stored sequence"), true)
	}
	return answer.Sequence, nil
}
