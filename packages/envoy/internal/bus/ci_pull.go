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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/natsconn"
)

type CIMessage struct {
	Subject      string
	Data         []byte
	Header       nats.Header
	StreamSeq    uint64
	ConsumerSeq  uint64
	Published    time.Time
	NumDelivered uint64
	msg          *nats.Msg
	conn         *nats.Conn
	confirmation *ciAckConfirmation
}

type ciAckConfirmation struct {
	ctx     context.Context
	reply   *nats.Subscription
	sendErr error
}

// WithAckConfirmation returns a copy that requests a broker reply when Ack sends.
func (m CIMessage) WithAckConfirmation(ctx context.Context) CIMessage {
	m.confirmation = &ciAckConfirmation{ctx: ctx}
	return m
}

func (m CIMessage) Ack() error {
	if confirmation := m.confirmation; confirmation != nil {
		if confirmation.reply != nil {
			return nats.ErrMsgAlreadyAckd
		}
		confirmation.reply, confirmation.sendErr = m.sendAckRequest(confirmation.ctx)
		return confirmation.sendErr
	}
	return m.msg.Ack()
}

func (m CIMessage) sendAckRequest(ctx context.Context) (*nats.Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.conn == nil {
		return nil, nats.ErrMsgNotBound
	}
	reply, err := m.conn.SubscribeSync(m.conn.NewInbox())
	if err != nil {
		return nil, err
	}
	if err := m.msg.RespondMsg(&nats.Msg{Reply: reply.Subject, Data: []byte("+ACK")}); err != nil {
		_ = reply.Unsubscribe()
		return nil, err
	}
	return reply, nil
}

// WaitForAckConfirmation waits for the reply to this message's Ack and closes its inbox.
func (m CIMessage) WaitForAckConfirmation() error {
	confirmation := m.confirmation
	if confirmation == nil || confirmation.reply == nil && confirmation.sendErr == nil {
		return errors.New("bus: no CI acknowledgment has been sent for confirmation")
	}
	if confirmation.sendErr != nil {
		return fmt.Errorf("send CI acknowledgment: %w", confirmation.sendErr)
	}
	defer func() { _ = confirmation.reply.Unsubscribe() }()
	if _, err := confirmation.reply.NextMsgWithContext(confirmation.ctx); err != nil {
		return fmt.Errorf("confirm CI acknowledgment: %w", err)
	}
	return nil
}

func (m CIMessage) Nak() error { return m.msg.Nak() }

func (m CIMessage) NakWithDelay(delay time.Duration) error { return m.msg.NakWithDelay(delay) }

func (m CIMessage) InProgress() error { return m.msg.InProgress() }

type CIConsumerState struct {
	Exists             bool
	StreamAbsent       bool
	NumPending         uint64
	NumAckPending      int
	AckFloorStreamSeq  uint64
	DeliveredStreamSeq uint64
	Created            int64
	Config             nats.ConsumerConfig
}

// IsReceiptConsumer reports whether the durable delivers all retained receipts until explicitly acknowledged.
func (s CIConsumerState) IsReceiptConsumer() bool {
	return s.Exists && s.Created > 0 && s.Config.AckPolicy == nats.AckExplicitPolicy &&
		s.Config.DeliverPolicy == nats.DeliverAllPolicy && s.Config.MaxDeliver == -1 &&
		s.Config.FilterSubject == cievidence.ReceiptsSubjects && len(s.Config.FilterSubjects) == 0
}

func (c *Client) CIConsumerInfo(ctx context.Context, durable string) (CIConsumerState, error) {
	return c.CIConsumerInfoOn(ctx, Stream, durable)
}

func (c *Client) CIConsumerInfoOn(ctx context.Context, stream, durable string) (CIConsumerState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.CONSUMER.INFO."+stream+"."+durable, nil)
	if err != nil {
		return CIConsumerState{}, err
	}
	var response struct {
		nats.ConsumerInfo
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return CIConsumerState{}, fmt.Errorf("bus: read the info of %s's %s: %w", stream, durable, err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("Client.CIConsumerInfoOn", "CONSUMER.INFO", int(response.Error.ErrorCode))
		switch response.Error.ErrorCode {
		case jetstream.JSErrCodeConsumerNotFound:
			return CIConsumerState{}, nil
		case jetstream.JSErrCodeStreamNotFound:
			return CIConsumerState{StreamAbsent: true}, nil
		}
		return CIConsumerState{}, fmt.Errorf("bus: read the info of %s's %s: %w", stream, durable, response.Error)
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

var errCINotConnected = errors.New("bus: no NATS connection to pull the CI durable on")

const (
	pullMargin    = time.Second
	pullReplyRoom = 64
)

type pulledConsumer struct{ stream, durable string }

func (c *Client) ownDeliveries(stream, durable string) *natsconn.OwnDeliveries {
	key := pulledConsumer{stream, durable}
	if own, ok := c.ciDeliveries.Load(key); ok {
		return own.(*natsconn.OwnDeliveries)
	}
	own, _ := c.ciDeliveries.LoadOrStore(key, natsconn.NewOwnDeliveries(stream, durable, c.log(), c.ownClock()))
	return own.(*natsconn.OwnDeliveries)
}

func (c *Client) FetchCI(ctx context.Context, durable string, max int, wait time.Duration) ([]CIMessage, error) {
	return c.FetchCIFrom(ctx, Stream, durable, max, wait)
}

func (c *Client) FetchCIFrom(ctx context.Context, stream, durable string, max int, wait time.Duration) ([]CIMessage, error) {
	conn := c.ConnectedConn()
	if conn == nil {
		return nil, errCINotConnected
	}
	messages := make([]CIMessage, 0, max)
	err := PullOwn(ctx, conn, cmp.Or(c.pullClock, clock.Real()), c.ownDeliveries(stream, durable), max, wait, func(msg *nats.Msg, meta *nats.MsgMetadata) {
		messages = append(messages, CIMessage{
			Subject: msg.Subject, Data: msg.Data, Header: msg.Header,
			StreamSeq: meta.Sequence.Stream, ConsumerSeq: meta.Sequence.Consumer, Published: meta.Timestamp,
			NumDelivered: meta.NumDelivered,
			msg:          msg,
			conn:         conn,
		})
	})
	return messages, err
}

// PullOwn sends one pull for up to most messages of own's consumer, which the server answers within
// wait, and hands each to take. It returns once most came, the server ended the pull or wait ran out,
// none of which is an error. A context that has ended sends no pull, since nobody would read the
// message that it brings. It leaves what another consumer delivered as it is and waits on.
//
// A message with a reply address is a stored one, whatever its headers say. PullOwn reads the inbox
// through a channel for that: nats.go's NextMsg and Fetch take an empty stored message with Status 503
// for the server's answer, and Fetch takes one with Status 100 for a heartbeat and publishes to the
// subject that its Nats-Consumer-Stalled header names.
//
// The server ends the pull before ctx does, since a message that it sends to an inbox that is gone
// waits out the consumer's acknowledgement wait. A pull for one message has no no_wait: with that the
// server refuses it at once while other pulls wait for more messages than the consumer has pending.
func PullOwn(ctx context.Context, conn *nats.Conn, clk clock.Clock, own *natsconn.OwnDeliveries, most int, wait time.Duration, take func(*nats.Msg, *nats.MsgMetadata)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		wait = max(min(wait, left-min(pullMargin, left/2)), time.Nanosecond)
	}
	stream, consumer := own.Reader()
	inbox := conn.NewInbox()
	replies := make(chan *nats.Msg, most+pullReplyRoom)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		return fmt.Errorf("bus: subscribe the inbox of a pull of %s on %s: %w", consumer, stream, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	closed := conn.StatusChanged(nats.CLOSED)
	defer conn.RemoveStatusListener(closed)
	request, err := json.Marshal(struct {
		Batch   int   `json:"batch"`
		Expires int64 `json:"expires"`
		NoWait  bool  `json:"no_wait,omitempty"`
	}{Batch: most, Expires: wait.Nanoseconds(), NoWait: most > 1})
	if err != nil {
		return err
	}
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+stream+"."+consumer, inbox, request); err != nil {
		return fmt.Errorf("bus: send a pull of %s on %s: %w", consumer, stream, err)
	}
	bounded, cancel := clk.WithTimeout(ctx, wait+pullMargin)
	defer cancel()
	for taken := 0; taken < most; {
		var msg *nats.Msg
		select {
		case msg = <-replies:
		case <-closed:
			return nats.ErrConnectionClosed
		case <-bounded.Done():
			return ctx.Err()
		}
		if status, description := pullStatus(msg); status != "" && len(msg.Data) == 0 {
			switch status {
			case pullStatusHeartbeat:
				continue
			case "404", pullStatusExpired:
				return nil
			case pullStatusNoResponders:
				return nats.ErrNoResponders
			default:
				return fmt.Errorf("bus: the server refused a pull of %s on %s: %s %s", consumer, stream, status, description)
			}
		}
		if meta, delivered := own.Of(msg); delivered {
			take(msg, meta)
			taken++
		}
	}
	return nil
}
