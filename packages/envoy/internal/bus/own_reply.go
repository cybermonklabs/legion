package bus

import (
	"context"
	"crypto/rand"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

// TransferReplyPrefix starts each address on which the server answers Dispatch, or a listener in the cluster, about a
// record of a session's move (native.TransfersBucket). A host's user holds no read of those records and hears each
// answer on the ordinary inbox, so a read that asks there shows it the record.
const TransferReplyPrefix = "_INBOX_envoy._transfers."

type replyPrefix func(conn *nats.Conn) string

func repliesUnder(prefix string) replyPrefix { return func(*nats.Conn) string { return prefix } }

func repliesOnOwnInbox(conn *nats.Conn) string { return conn.NewInbox() + "." }

// askOnOwnReply sends request on client's connection with a reply subject under prefix and returns the
// first reply. A refusal of request's subject while it waits makes it uncertain (refusedByContext); a
// request that is safe to send twice (sendsSafelyTwice) then goes out again on a connection of its own
// for the definite answer.
func askOnOwnReply(ctx context.Context, client *Client, prefix replyPrefix, request *nats.Msg) (*nats.Msg, error) {
	if client == nil {
		return nil, ErrReconnecting
	}
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
	reply, err := RequestOnConnectionWithoutWait(ctx, client, func(ctx context.Context) (*nats.Msg, error) {
		conn := client.Connection()
		if conn == nil {
			return nil, ErrReconnecting
		}
		return refusedByContext(client, ctx, conn, func() []string { return []string{request.Subject} }, func(ctx context.Context) (*nats.Msg, error) {
			return askOnce(ctx, conn, prefix(conn), request)
		})
	})
	if !sendsSafelyTwice(request) {
		return reply, err
	}
	return answeredDefinitely(ctx, client, reply, err, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
		return askDefinitely(ctx, nc, request, prefix)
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
	armOpenPublish(ctx)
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

func (c *Client) withinBucketRead(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, bounded := ctx.Deadline(); bounded {
		return ctx, func() {}
	}
	return clock.WithShownTimeout(c.ownClock(), ctx, c.ownBucketReadTimeout())
}
