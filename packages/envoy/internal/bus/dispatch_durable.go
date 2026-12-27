package bus

import (
	"context"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const DispatchDrainTimeout = nats.DefaultDrainTimeout

var (
	ErrDispatchConsumerNotFound     = nats.ErrConsumerNotFound
	ErrDispatchConnectionClosed     = nats.ErrConnectionClosed
	ErrDispatchReconnectBufExceeded = nats.ErrReconnectBufExceeded
	ErrDispatchTimeout              = nats.ErrTimeout
)

type DispatchDurable struct {
	client *Client
	name   string
}

func (c *Client) DispatchDurable(name string) *DispatchDurable {
	return &DispatchDurable{client: c, name: name}
}

func (d *DispatchDurable) NewInbox() string { return d.client.NewInbox() }
func (d *DispatchDurable) Info(ctx context.Context) (*DispatchConsumerInfo, error) {
	return dispatchConsumerInfo(d.InfoTransport(ctx))
}
func (d *DispatchDurable) InfoWhileHeld(ctx context.Context) (*DispatchConsumerInfo, error) {
	return dispatchConsumerInfo(d.InfoWhileHeldTransport(ctx))
}

func (d *DispatchDurable) InfoTransport(ctx context.Context) (*nats.ConsumerInfo, error) {
	return RequestOnConnection(ctx, d.client, d.info)
}

func (d *DispatchDurable) InfoWhileHeldTransport(ctx context.Context) (*nats.ConsumerInfo, error) {
	return RequestOnConnectionWithoutWait(ctx, d.client, d.info)
}

func (d *DispatchDurable) info(ctx context.Context) (*nats.ConsumerInfo, error) {
	return d.client.JS().ConsumerInfo(Stream, d.name, nats.Context(ctx))
}
func (d *DispatchDurable) Create(ctx context.Context, config DispatchConsumerConfig) (*DispatchConsumerInfo, error) {
	return dispatchConsumerInfo(d.CreateTransport(ctx, config.transport()))
}
func (d *DispatchDurable) Update(ctx context.Context, config DispatchConsumerConfig) (*DispatchConsumerInfo, error) {
	return dispatchConsumerInfo(d.UpdateTransport(ctx, config.transport()))
}

func (d *DispatchDurable) CreateTransport(ctx context.Context, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	config.Name, config.Durable = "", d.name
	return RequestOnConnection(ctx, d.client, func(call context.Context) (*nats.ConsumerInfo, error) {
		return d.client.JS().AddConsumer(Stream, &config, nats.Context(call))
	})
}

func (d *DispatchDurable) UpdateTransport(ctx context.Context, config nats.ConsumerConfig) (*nats.ConsumerInfo, error) {
	config.Name, config.Durable = "", d.name
	return RequestOnConnection(ctx, d.client, func(call context.Context) (*nats.ConsumerInfo, error) {
		return d.client.UpdateExistingConsumer(call, Stream, config)
	})
}

func (d *DispatchDurable) StreamInfoWhileHeld(ctx context.Context) (*nats.StreamInfo, error) {
	return RequestOnConnectionWithoutWait(ctx, d.client, func(call context.Context) (*nats.StreamInfo, error) {
		return d.client.JS().StreamInfo(Stream, nats.Context(call))
	})
}

func (d *DispatchDurable) Delete(ctx context.Context) error {
	_, err := RequestOnConnection(ctx, d.client, func(call context.Context) (struct{}, error) {
		return struct{}{}, d.client.JS().DeleteConsumer(Stream, d.name, nats.Context(call))
	})
	return err
}

func (d *DispatchDurable) Bind(filter, inbox string, deliver nats.MsgHandler) (*nats.Subscription, error) {
	ack := "$JS.ACK." + Stream + "." + d.name + "."
	return d.client.Subscribe(filter, func(message *nats.Msg) {
		if !strings.HasPrefix(message.Reply, ack) {
			return
		}
		deliver(message)
	}, nats.Bind(Stream, d.name), nats.ManualAck(), nats.DeliverSubject(inbox), nats.SkipConsumerLookup())
}

func (d *DispatchDurable) ReleaseFailed(filter string) { d.client.ReleaseFailed(filter) }

func (d *DispatchDurable) Drain(sub *nats.Subscription) (*nats.Subscription, error) {
	return d.client.DrainSubscription(sub)
}

func (d *DispatchDurable) MarkUnconfirmed() func() { return d.client.MarkUnconfirmed() }

func (d *DispatchDurable) ConfirmMarked(wait time.Duration) bool { return d.client.ConfirmMarked(wait) }

func (d *DispatchDurable) ConfirmMarkedWithin(ctx context.Context, wait time.Duration) bool {
	settled, _, _ := Bounded(ctx, nil, func() (bool, error) { return d.ConfirmMarked(wait), nil })
	return settled
}

func (d *DispatchDurable) StreamBoundsWhileHeld(ctx context.Context) (uint64, uint64, error) {
	info, err := d.StreamInfoWhileHeld(ctx)
	if err != nil {
		return 0, 0, err
	}
	return info.State.FirstSeq, info.State.LastSeq, nil
}

func (d *DispatchDurable) Sever() { d.client.Sever() }

func (d *DispatchDurable) ConnectionUp() bool { return ConnectionUp(d.client.Connection()) }

func (d *DispatchDurable) ConnectionChanged() <-chan struct{} { return d.client.ConnectionChanged() }
