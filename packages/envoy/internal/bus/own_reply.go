package bus

import (
	"context"
	"crypto/rand"

	"github.com/nats-io/nats.go"
)

// askOnOwnReply sends request with a reply address of its own, prefix followed by 128 random bits, and answers the
// message that has that address for its subject. nats.go's Request takes whatever arrives under the connection's shared
// inbox for the answer to the one request that waits, and a push consumer has the server deliver a stored message there
// under its stream subject. It waits for nats.go's connection lock, so its caller bounds it.
func askOnOwnReply(ctx context.Context, conn *nats.Conn, prefix string, request *nats.Msg) (*nats.Msg, error) {
	request.Reply = prefix + rand.Text()
	replies, err := conn.SubscribeSync(request.Reply)
	if err != nil {
		return nil, Reconnecting(err)
	}
	defer func() { _ = replies.Unsubscribe() }()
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
