package bus

import (
	"context"
	"crypto/rand"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

func (c *Client) withinBucketRead(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, bounded := ctx.Deadline(); bounded || c == nil {
		return ctx, func() {}
	}
	return clock.WithShownTimeout(c.ownClock(), ctx, c.ownBucketReadTimeout())
}

func askOnOwnReply(ctx context.Context, client *Client, prefix string, request *nats.Msg) (*nats.Msg, error) {
	if client == nil {
		return nil, ErrReconnecting
	}
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
	return RequestOnConnectionWithoutWait(ctx, client, func(ctx context.Context) (*nats.Msg, error) {
		return refusedByContext(client, ctx, func() []string { return []string{request.Subject} }, func(ctx context.Context) (*nats.Msg, error) {
			conn := client.Connection()
			if conn == nil {
				return nil, ErrReconnecting
			}
			return askOnce(ctx, conn, prefix, request)
		})
	})
}

func askOnce(ctx context.Context, conn *nats.Conn, prefix string, request *nats.Msg) (*nats.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	request.Reply = prefix + rand.Text()
	replies, err := conn.SubscribeSync(request.Reply)
	if err != nil {
		return nil, Reconnecting(err)
	}
	defer func() { _ = replies.Unsubscribe() }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := conn.PublishMsg(request); err != nil {
		return nil, Reconnecting(err)
	}
	for {
		message, err := replies.NextMsgWithContext(ctx)
		if err != nil {
			return nil, err
		}
		if message.Subject == request.Reply {
			return message, nil
		}
	}
}
