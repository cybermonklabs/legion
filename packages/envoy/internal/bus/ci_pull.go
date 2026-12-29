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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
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
}

func (m CIMessage) Ack() error { return m.msg.Ack() }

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
		})
	}
	return messages, nil
}

// NotificationPull reads an ephemeral consumer on the connection that created it.
type NotificationPull struct {
	watch connWatch
	name  string
}

// CreateNotificationPull creates an ephemeral notification consumer for a bounded read.
func (c *Client) CreateNotificationPull(ctx context.Context, config jetstream.ConsumerConfig) (*NotificationPull, error) {
	changed := c.ConnectionChanged()
	conn := c.ConnectedConn()
	if conn == nil {
		return nil, ErrRequestLostWithConnection
	}
	if err := c.markerUnreadWithin(ctx, conn); err != nil {
		return nil, err
	}
	watch, answered := readWithin(ctx, func() connWatch { return c.watchConnectionOn(changed, conn) })
	if !answered {
		return nil, context.Cause(ctx)
	}
	pull := &NotificationPull{watch: watch, name: config.Name}
	data, err := json.Marshal(consumerConfigRequest{Stream: Stream, Config: &config, Action: "create"})
	if err != nil {
		return nil, err
	}
	if err := pull.consumerAction(ctx, "CREATE", data); err != nil {
		return nil, err
	}
	return pull, nil
}

// CheckInfo confirms that the new consumer is readable.
func (p *NotificationPull) CheckInfo(ctx context.Context) error {
	return p.consumerAction(ctx, "INFO", nil)
}

func (p *NotificationPull) consumerAction(ctx context.Context, op string, data []byte) error {
	reply, err := p.request(ctx, op, data, 0)
	if err != nil {
		return err
	}
	var response consumerResponse
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return err
	}
	if response.Error != nil {
		eventline.APIErrorCode("NotificationPull.consumerAction", "CONSUMER."+op, int(response.Error.ErrorCode))
		return response.Error
	}
	return nil
}

// DeleteNotificationConsumer removes the named consumer on the client's current connection.
func (c *Client) DeleteNotificationConsumer(ctx context.Context, name string) error {
	response, _, err := Bounded(ctx, nil, func() (consumerResponse, error) {
		var response consumerResponse
		err := c.consumerRequest(ctx, consumerAPI("DELETE", name), nil, &response)
		return response, err
	})
	if err != nil {
		return err
	}
	if response.Error != nil && !errors.Is(response.Error, jetstream.ErrConsumerNotFound) {
		return response.Error
	}
	return nil
}

// Next pulls one message, with the same idle heartbeat bound as JetStream Fetch.
func (p *NotificationPull) Next(ctx context.Context, expires time.Duration) (*nats.Msg, error) {
	const interval = 5 * time.Second
	var heartbeat time.Duration
	if expires >= 2*interval {
		heartbeat = interval
	}
	data, err := json.Marshal(struct {
		Batch     int           `json:"batch"`
		Expires   time.Duration `json:"expires"`
		Heartbeat time.Duration `json:"idle_heartbeat,omitempty"`
	}{Batch: 1, Expires: expires, Heartbeat: heartbeat})
	if err != nil {
		return nil, err
	}
	msg, err := p.request(ctx, "MSG.NEXT", data, heartbeat)
	if err != nil {
		return nil, err
	}
	if status, description := pullStatus(msg); status != "" {
		return nil, fmt.Errorf("bus: pull of notification consumer %s: %s %s", p.name, status, description)
	}
	return msg, nil
}

func (p *NotificationPull) request(ctx context.Context, op string, data []byte, heartbeat time.Duration) (*nats.Msg, error) {
	watch := p.watch
	bounded, stop := watch.bound(ctx)
	defer stop()
	reply, answered, err := Bounded(bounded, nil, func() (*nats.Msg, error) {
		if watch.lost() {
			return nil, ErrRequestLostWithConnection
		}
		return p.requestOnConnection(bounded, op, data, heartbeat)
	})
	if !answered {
		return nil, context.Cause(bounded)
	}
	return reply, err
}

func (p *NotificationPull) requestOnConnection(requestCtx context.Context, op string, data []byte, heartbeat time.Duration) (*nats.Msg, error) {
	conn, client := p.watch.conn, p.watch.client
	inbox := conn.NewInbox()
	requestCtx, unwatch := client.watchNotificationInbox(requestCtx, conn, inbox)
	defer unwatch()
	replies := make(chan *nats.Msg, 1)
	sub, err := conn.Subscribe(inbox, func(msg *nats.Msg) {
		select {
		case replies <- msg:
		case <-requestCtx.Done():
		}
	})
	if err != nil {
		return nil, err
	}
	defer endReplies(sub, false)
	subject := consumerAPI(op, p.name)
	return refusedByContext(client, requestCtx, func() []string { return []string{subject} }, func(sendCtx context.Context) (*nats.Msg, error) {
		if sendCtx.Err() != nil {
			return nil, context.Cause(sendCtx)
		}
		if err := conn.PublishRequest(subject, inbox, data); err != nil {
			return nil, err
		}
		return nextNotificationReply(sendCtx, replies, heartbeat)
	})
}

func nextNotificationReply(ctx context.Context, replies <-chan *nats.Msg, heartbeat time.Duration) (*nats.Msg, error) {
	for {
		wait, cancel := ctx, func() {}
		if heartbeat > 0 {
			wait, cancel = context.WithTimeout(ctx, 2*heartbeat)
		}
		select {
		case msg := <-replies:
			cancel()
			if status, _ := pullStatus(msg); status != pullStatusHeartbeat {
				return msg, nil
			}
		case <-wait.Done():
			cancel()
			if cause := context.Cause(ctx); cause != nil {
				return nil, cause
			}
			return nil, jetstream.ErrNoHeartbeat
		}
	}
}
