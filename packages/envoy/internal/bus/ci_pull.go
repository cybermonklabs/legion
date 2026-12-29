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

var ErrCIPullRefused = errors.New("bus: the server refused the CI durable's pull")

var errCINotConnected = errors.New("bus: no NATS connection to pull the CI durable on")

const ciPullMargin = time.Second

func (c *Client) FetchCI(ctx context.Context, durable string, max int, wait time.Duration) ([]CIMessage, error) {
	return c.FetchCIFrom(ctx, Stream, durable, max, wait)
}

func (c *Client) FetchCIFrom(ctx context.Context, stream, durable string, max int, wait time.Duration) ([]CIMessage, error) {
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
	subject := "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + durable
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
			conn:         conn,
		})
	}
	return messages, nil
}
