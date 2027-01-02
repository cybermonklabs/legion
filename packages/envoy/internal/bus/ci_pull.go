package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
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
}

func (m CIMessage) Ack() error { return m.msg.Ack() }

func (m CIMessage) Nak() error { return m.msg.Nak() }

func (m CIMessage) NakWithDelay(delay time.Duration) error { return m.msg.NakWithDelay(delay) }

// CIConsumerState is what the server answered about a CI durable. Where Counting is set, the server was
// still counting the messages that wait: a NumPending above 0 is then an upper bound.
type CIConsumerState struct {
	Exists             bool
	StreamAbsent       bool
	Counting           bool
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
		Counting bool                `json:"counting"`
		Error    *jetstream.APIError `json:"error"`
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
		Counting:           response.Counting,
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
	_, err := PullOwn(ctx, conn, cmp.Or(c.pullClock, clock.Real()), c.ownDeliveries(stream, durable), max, wait, func(msg *nats.Msg, meta *nats.MsgMetadata) {
		messages = append(messages, CIMessage{
			Subject: msg.Subject, Data: msg.Data, Header: msg.Header,
			StreamSeq: meta.Sequence.Stream, ConsumerSeq: meta.Sequence.Consumer, Published: meta.Timestamp,
			NumDelivered: meta.NumDelivered,
			msg:          msg,
		})
	})
	return messages, err
}

// PullOwn sends one pull for up to most messages of own's consumer, which the server answers within
// wait, and hands each to take. It returns once most came, the server ended the pull or wait ran out,
// none of which is an error. over is false where wait ran out without a word of the server that the pull
// is over. A context that has ended sends no pull, since nobody would read the message that it brings.
// PullOwn leaves what another consumer delivered as it is and waits on.
//
// A message with a reply address is a stored one and goes to take, whatever its headers say. PullOwn
// reads the inbox through a channel to tell it from the server's own answers.
//
// The server ends the pull before ctx does, since a message that it sends to an inbox that is gone
// waits out the consumer's acknowledgement wait. A pull for one message has no no_wait: with that the
// server refuses it at once while other pulls wait for more messages than the consumer has pending.
func PullOwn(ctx context.Context, conn *nats.Conn, clk clock.Clock, own *natsconn.OwnDeliveries, most int, wait time.Duration, take func(*nats.Msg, *nats.MsgMetadata)) (over bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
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
		return false, fmt.Errorf("bus: subscribe the inbox of a pull of %s on %s: %w", consumer, stream, err)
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
		return false, err
	}
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+stream+"."+consumer, inbox, request); err != nil {
		return false, fmt.Errorf("bus: send a pull of %s on %s: %w", consumer, stream, err)
	}
	bounded, cancel := clk.WithTimeout(ctx, wait+pullMargin)
	defer cancel()
	for taken := 0; taken < most; {
		var msg *nats.Msg
		select {
		case msg = <-replies:
		case <-closed:
			return false, nats.ErrConnectionClosed
		case <-bounded.Done():
			return false, ctx.Err()
		}
		if status, description := pullStatus(msg); status != "" && len(msg.Data) == 0 {
			switch status {
			case pullStatusHeartbeat:
				continue
			case "404", pullStatusExpired:
				return true, nil
			case pullStatusNoResponders:
				return false, nats.ErrNoResponders
			default:
				return false, fmt.Errorf("bus: the server refused a pull of %s on %s: %s %s", consumer, stream, status, description)
			}
		}
		if meta, delivered := own.Of(msg); delivered {
			take(msg, meta)
			taken++
		}
	}
	return true, nil
}

// NotificationPull reads an ephemeral consumer on the connection that created it.
type NotificationPull struct {
	watch  connWatch
	stream string
	name   string
	create string
	own    *natsconn.OwnDeliveries
}

// CreateNotificationPull creates an ephemeral notification consumer for a bounded read.
//
// An error that wraps ErrUnsent ended the call before it handed the create to NATS, so no consumer
// was made. So does each request of the pull: an error that wraps ErrUnsent sent nothing.
func (c *Client) CreateNotificationPull(ctx context.Context, config jetstream.ConsumerConfig) (*NotificationPull, error) {
	return c.createPull(ctx, Stream, consumerAPI("CREATE", config.Name), config)
}

// CreateCICopyPull creates an ephemeral consumer on the CI copy stream (cievidence.CopiesStream) for a bounded read.
// Its create names the consumer's one filter subject, the only create a listener's grant takes on that stream.
func (c *Client) CreateCICopyPull(ctx context.Context, config jetstream.ConsumerConfig) (*NotificationPull, error) {
	return c.createPull(ctx, cievidence.CopiesStream, ciCopyConsumerAPI("CREATE", config.Name)+"."+config.FilterSubject, config)
}

func (c *Client) createPull(ctx context.Context, stream, create string, config jetstream.ConsumerConfig) (*NotificationPull, error) {
	changed := c.ConnectionChanged()
	conn := c.ConnectedConn()
	if conn == nil {
		return nil, unsentBy(ErrRequestLostWithConnection)
	}
	if err := c.markerUnreadWithin(ctx, conn); err != nil {
		return nil, unsentBy(err)
	}
	watch, answered := readWithin(ctx, func() connWatch { return c.watchConnectionOn(changed, conn) })
	if !answered {
		return nil, unsentBy(context.Cause(ctx))
	}
	pull := &NotificationPull{
		watch:  watch,
		stream: stream,
		name:   config.Name,
		create: create,
		own:    natsconn.NewOwnDeliveries(stream, config.Name, c.log(), c.ownClock()),
	}
	data, err := json.Marshal(consumerConfigRequest{Stream: stream, Config: &config, Action: "create"})
	if err != nil {
		return nil, unsentBy(err)
	}
	if err := pull.consumerAction(ctx, "CREATE", data); err != nil {
		return nil, err
	}
	return pull, nil
}

func ciCopyConsumerAPI(op, name string) string {
	return "$JS.API.CONSUMER." + op + "." + cievidence.CopiesStream + "." + name
}

func (p *NotificationPull) subject(op string) string {
	if op == "CREATE" {
		return p.create
	}
	return "$JS.API.CONSUMER." + op + "." + p.stream + "." + p.name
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
	return c.deletePullConsumer(ctx, consumerAPI("DELETE", name))
}

// DeleteCICopyConsumer removes the named consumer of the CI copy stream on the client's current connection.
func (c *Client) DeleteCICopyConsumer(ctx context.Context, name string) error {
	return c.deletePullConsumer(ctx, ciCopyConsumerAPI("DELETE", name))
}

func (c *Client) deletePullConsumer(ctx context.Context, subject string) error {
	response, _, err := Bounded(ctx, nil, func() (consumerResponse, error) {
		var response consumerResponse
		err := c.consumerRequest(ctx, subject, nil, &response)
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

// NotificationConsumerMissing reads the named consumer on the client's current connection and
// reports whether the server answers that the stream holds no consumer of that name.
func (c *Client) NotificationConsumerMissing(ctx context.Context, name string) (bool, error) {
	return c.consumerMissing(ctx, consumerAPI("INFO", name))
}

// CICopyConsumerMissing reads the named consumer of the CI copy stream on the client's current connection and reports
// whether the server answers that the stream holds no consumer of that name.
func (c *Client) CICopyConsumerMissing(ctx context.Context, name string) (bool, error) {
	return c.consumerMissing(ctx, ciCopyConsumerAPI("INFO", name))
}

func (c *Client) consumerMissing(ctx context.Context, info string) (bool, error) {
	response, _, err := Bounded(ctx, nil, func() (consumerResponse, error) {
		var response consumerResponse
		err := c.consumerRequest(ctx, info, nil, &response)
		return response, err
	})
	switch {
	case err != nil:
		return false, err
	case response.Error == nil:
		return false, nil
	case errors.Is(response.Error, jetstream.ErrConsumerNotFound):
		return true, nil
	}
	return false, response.Error
}

// UnansweredCreateSettles is how long after a consumer create that brought no answer a read that
// finds no such consumer shows that the create was lost: a younger "not found" proves nothing, as
// the server also answers it for a consumer it is still making (SessionConsumers.CreateUnderWay).
const UnansweredCreateSettles = unansweredCreateSettles

// Stopped is closed once the client's Close or Drain begins.
func (c *Client) Stopped() <-chan struct{} {
	return c.stopCh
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
	var sending atomic.Int32
	reply, answered, err := Bounded(bounded, nil, func() (*nats.Msg, error) {
		if watch.lost() {
			return nil, unsentBy(ErrRequestLostWithConnection)
		}
		return p.requestOnConnection(bounded, op, data, heartbeat, &sending)
	})
	if !answered {
		if sending.CompareAndSwap(pullSendOpen, pullSendLeft) {
			return nil, unsentBy(context.Cause(bounded))
		}
		return nil, context.Cause(bounded)
	}
	return reply, err
}

const (
	pullSendOpen int32 = iota
	pullSendStarted
	pullSendLeft
)

func (p *NotificationPull) requestOnConnection(bounded context.Context, op string, data []byte, heartbeat time.Duration, sending *atomic.Int32) (*nats.Msg, error) {
	conn, client := p.watch.conn, p.watch.client
	inbox := conn.NewInbox()
	requestCtx, unwatch := client.watchNotificationInbox(bounded, conn, inbox)
	defer unwatch()
	replies := make(chan *nats.Msg, 1)
	sub, err := conn.Subscribe(inbox, func(msg *nats.Msg) {
		if status, _ := pullStatus(msg); op == "MSG.NEXT" && status == "" {
			if _, delivered := p.own.Of(msg); !delivered {
				return
			}
		}
		select {
		case replies <- msg:
		case <-requestCtx.Done():
		}
	})
	if err != nil {
		return nil, unsentBy(err)
	}
	defer endReplies(sub, false)
	subject := p.subject(op)
	return refusedByContext(client, requestCtx, func() []string { return []string{subject} }, func(sendCtx context.Context) (*nats.Msg, error) {
		if !sending.CompareAndSwap(pullSendOpen, pullSendStarted) {
			return nil, unsentBy(context.Cause(bounded))
		}
		if sendCtx.Err() != nil {
			return nil, unsentBy(context.Cause(sendCtx))
		}
		if err := conn.PublishRequest(subject, inbox, data); err != nil {
			return nil, unsentBy(err)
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
