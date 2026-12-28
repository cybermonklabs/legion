package bus

import (
	"context"
	"crypto/rand"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

// askOnOwnReply sends request over client with a reply address of its own, prefix followed by 128 random bits, and
// answers the message that has that address for its subject. nats.go's Request takes whatever arrives under the
// connection's shared inbox for the answer to the one request that waits, and a push consumer has the server deliver a
// stored message there under its stream subject. An empty prefix is the connection's own inbox. Whoever sees an address
// under prefix can answer on it first, also through a direct get, whose reply no publish right holds back.
//
// It returns by the end of ctx, or of client's bucket read limit where ctx has none, and sends nothing after that:
// nats.go holds its connection lock through a reconnect's handshake, so the request waits for it away from the caller. It
// returns at once where the server refuses client the request's subject.
func askOnOwnReply(ctx context.Context, client *Client, prefix string, request *nats.Msg) (*nats.Msg, error) {
	if client == nil {
		return nil, ErrReconnecting
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithShownTimeout(client.ownClock(), ctx, client.ownBucketReadTimeout())
		defer cancel()
	}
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
	if prefix == "" {
		prefix = conn.NewInbox() + "."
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
