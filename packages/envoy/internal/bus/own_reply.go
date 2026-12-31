package bus

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

type replyPrefix func(conn *nats.Conn) string

func repliesUnder(prefix string) replyPrefix { return func(*nats.Conn) string { return prefix } }

func repliesOnOwnInbox(conn *nats.Conn) string { return conn.NewInbox() + "." }

func askOnOwnReply(ctx context.Context, client *Client, prefix replyPrefix, request *nats.Msg) (*nats.Msg, error) {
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
			return askOnce(ctx, conn, prefix(conn), request)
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

func publishAnsweredAtRoot(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (*nats.PubAck, error) {
	reply, err := askOnce(ctx, conn, nats.InboxPrefix, msg)
	if errors.Is(err, nats.ErrNoResponders) {
		return nil, nats.ErrNoStreamResponse
	}
	if err != nil {
		return nil, err
	}
	ack, _ := readPublishAcknowledgement(reply.Data)
	switch {
	case ack.Error != nil:
		return nil, ack.Error
	case ack.Stream == "":
		return nil, nats.ErrInvalidJSAck
	}
	return &nats.PubAck{Stream: ack.Stream, Sequence: ack.Seq, Duplicate: ack.Duplicate}, nil
}

func (c *Client) withinBucketRead(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, bounded := ctx.Deadline(); bounded {
		return ctx, func() {}
	}
	return clock.WithShownTimeout(c.ownClock(), ctx, c.ownBucketReadTimeout())
}
