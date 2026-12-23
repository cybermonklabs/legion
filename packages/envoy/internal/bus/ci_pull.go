package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
)

// CIMessage is one message a pull of a durable of the notification stream delivered (FetchCI): its
// subject, its data and headers as the stream stores them, its stream sequence and publish time, its
// delivery's sequence on the durable (ConsumerSeq, which only grows on one durable, so one that goes
// back means the durable was created again), and how many times the server has delivered it
// (NumDelivered, 1 on its first delivery). Its acknowledgements go to the reply subject the server
// gave it, on the connection that pulled it.
type CIMessage struct {
	Subject      string
	Data         []byte
	Header       nats.Header
	StreamSeq    uint64
	ConsumerSeq  uint64
	Published    time.Time
	NumDelivered uint64
	msg          *nats.Msg
}

// Ack acknowledges the message: the durable never delivers it again.
func (m CIMessage) Ack() error { return m.msg.Ack() }

// Nak hands the message back for the durable to deliver again at once.
func (m CIMessage) Nak() error { return m.msg.Nak() }

// NakWithDelay hands the message back for the durable to deliver again after delay.
func (m CIMessage) NakWithDelay(delay time.Duration) error { return m.msg.NakWithDelay(delay) }

// InProgress tells the server the message is still being worked on, which starts its ack wait
// again.
func (m CIMessage) InProgress() error { return m.msg.InProgress() }

// CIConsumerState is what one CONSUMER.INFO reads of a durable of the notification stream. Exists is
// false, and every other field but StreamAbsent zero, where the server holds no such durable;
// StreamAbsent is true where it holds no such stream either, which the listener creates.
type CIConsumerState struct {
	Exists       bool
	StreamAbsent bool
	// NumPending is how many messages that match the durable's filters it has not delivered yet.
	NumPending uint64
	// NumAckPending is how many it delivered and has had no acknowledgement of.
	NumAckPending int
	// AckFloorStreamSeq is the stream sequence below which every delivered message is acknowledged.
	AckFloorStreamSeq uint64
	// DeliveredStreamSeq is the stream sequence of the last message it delivered, 0 for none.
	DeliveredStreamSeq uint64
	// Created is the durable's created time in microseconds since the Unix epoch, as StreamEpoch is
	// a stream's: a durable deleted and created again has another.
	Created int64
	// Config is the durable's configuration as the server reports it.
	Config nats.ConsumerConfig
}

// CIConsumerInfo reads durable of the notification stream with one CONSUMER.INFO, within ctx's
// bound, on a subject Dispatch's grant holds ($JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.<durable>).
// A durable or stream the server does not hold answers Exists false and no error.
func (c *Client) CIConsumerInfo(ctx context.Context, durable string) (CIConsumerState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.CONSUMER.INFO."+Stream+"."+durable, nil)
	if err != nil {
		return CIConsumerState{}, err
	}
	var response struct {
		nats.ConsumerInfo
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return CIConsumerState{}, fmt.Errorf("bus: read the info of %s's %s: %w", Stream, durable, err)
	}
	if response.Error != nil {
		switch response.Error.ErrorCode {
		case jetstream.JSErrCodeConsumerNotFound:
			return CIConsumerState{}, nil
		case jetstream.JSErrCodeStreamNotFound:
			return CIConsumerState{StreamAbsent: true}, nil
		}
		return CIConsumerState{}, fmt.Errorf("bus: read the info of %s's %s: %w", Stream, durable, response.Error)
	}
	return CIConsumerState{
		Exists:             true,
		NumPending:         response.NumPending,
		NumAckPending:      response.NumAckPending,
		AckFloorStreamSeq:  response.AckFloor.Stream,
		DeliveredStreamSeq: response.Delivered.Stream,
		Created:            response.Created.UnixMicro(),
		Config:             response.Config,
	}, nil
}

// ErrCIPullRefused is the error of a pull the server ended with a status other than "no messages"
// or "request timeout": a durable deleted while the request waited, or one past its waiting
// requests. The error wraps it with the server's status and description.
var ErrCIPullRefused = errors.New("bus: the server refused the CI durable's pull")

// errCINotConnected is FetchCI's answer while c has no connection to pull on.
var errCINotConnected = errors.New("bus: no NATS connection to pull the CI durable on")

// ciPullMargin is how long FetchCI waits for the server's answer past the request's own expiry, the
// server's 408 that ends a request it could not fill. FetchCI arms the expiry and this margin as one
// wait on the client's pull clock (WithPullClock), the real clock unless a test holds it.
const ciPullMargin = time.Second

// FetchCI pulls up to max messages from durable of the notification stream: one pull request
// ($JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.<durable>, a subject Dispatch's grant holds) that
// expires after wait, answered on an inbox of c's connection. The request asks for no_wait with that
// expiry, which the server serves as one shot: it waits up to wait while the durable holds nothing,
// and ends the request as soon as it has delivered what the durable holds, so a lone message comes
// back at once rather than at the expiry. It returns once max messages came, the server ended the
// request (no messages, or its expiry, with what came before), or wait and ciPullMargin passed on
// the client's pull clock, or ctx ended; the messages that came before any of those are returned,
// each acknowledged through its own methods. A pull the server refused answers ErrCIPullRefused
// with whatever came before it, which the caller still has to settle. A message with a Status
// header and no body is the pull's own status, never a stored message: a stored message carries its
// stream metadata in its reply subject.
func (c *Client) FetchCI(ctx context.Context, durable string, max int, wait time.Duration) ([]CIMessage, error) {
	conn := c.ConnectedConn()
	if conn == nil {
		return nil, errCINotConnected
	}
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, fmt.Errorf("bus: subscribe the CI pull's inbox: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	request, err := json.Marshal(struct {
		Batch   int   `json:"batch"`
		Expires int64 `json:"expires"`
		NoWait  bool  `json:"no_wait"`
	}{Batch: max, Expires: wait.Nanoseconds(), NoWait: true})
	if err != nil {
		return nil, err
	}
	subject := "$JS.API.CONSUMER.MSG.NEXT." + Stream + "." + durable
	if err := conn.PublishRequest(subject, inbox, request); err != nil {
		return nil, fmt.Errorf("bus: send the CI durable's pull: %w", err)
	}
	bounded, cancel := cmp.Or(c.pullClock, clock.Real()).WithTimeout(ctx, wait+ciPullMargin)
	defer cancel()
	messages := make([]CIMessage, 0, max)
	for len(messages) < max {
		msg, err := sub.NextMsgWithContext(bounded)
		if err != nil {
			if bounded.Err() != nil && ctx.Err() == nil {
				return messages, nil
			}
			return messages, err
		}
		if status := msg.Header.Get("Status"); status != "" && len(msg.Data) == 0 {
			switch status {
			case "100":
				continue
			case "404", "408":
				return messages, nil
			default:
				return messages, fmt.Errorf("%w: %s %s", ErrCIPullRefused, status, msg.Header.Get("Description"))
			}
		}
		meta, err := msg.Metadata()
		if err != nil {
			return messages, fmt.Errorf("bus: read a CI message's metadata: %w", err)
		}
		messages = append(messages, CIMessage{
			Subject: msg.Subject, Data: msg.Data, Header: msg.Header,
			StreamSeq: meta.Sequence.Stream, ConsumerSeq: meta.Sequence.Consumer, Published: meta.Timestamp,
			NumDelivered: meta.NumDelivered,
			msg:          msg,
		})
	}
	return messages, nil
}
