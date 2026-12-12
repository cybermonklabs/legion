// Core messages a service sends and waits for on the client's connection, outside any stream:
// Send hands one to the connection, Flush confirms every Send before it, MaxPayload is the
// server's limit for one, and AwaitPublication waits for the next one published on a subject. The
// catch-up service sends a run's frames back to back and confirms them with one flush before its
// answer, and wakes a waiting read at the next notification on the subject it reads.

package bus

import (
	"cmp"
	"context"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
)

// Send hands msg, a core message with headers, to the connection and returns: it waits for no
// flush, so a run of frames costs no round trip each. Flush confirms every Send made before it. A
// subject NATS does not accept is ErrInvalidSubject or ErrTooLarge, and a message past the
// server's max payload ErrTooLarge, each refused before anything is sent; a send nats.go refuses
// while it reconnects the connection is ErrReconnecting, and nothing of it is sent later. msg is
// left as it came.
func (c *Client) Send(msg SubjectWrite) error {
	if err := checkSubject(msg.Subject); err != nil {
		return fmt.Errorf("bus: send on %s: %w", msg.Subject, err)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return fmt.Errorf("bus: send on %s: %w", msg.Subject, err)
	}
	out := &nats.Msg{Subject: msg.Subject, Header: msg.Header, Data: msg.Data}
	if err := conn.PublishMsg(out); err != nil {
		return fmt.Errorf("bus: send on %s: %w", msg.Subject, c.refused(err, out))
	}
	return nil
}

// Flush waits for the server to answer a ping sent after every message the connection holds, so
// every Send made before it has reached the server once it returns nil. ctx bounds the wait; one
// carrying no deadline is bounded by the client's request wait, or nats.go's own ten seconds
// (flushWait) for a client that set none. A flush nats.go refuses while it reconnects the
// connection is ErrReconnecting: a Send before it may not have reached the server.
func (c *Client) Flush(ctx context.Context) error {
	conn, err := c.liveConnection()
	if err != nil {
		return fmt.Errorf("bus: flush: %w", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmp.Or(c.requestWait, flushWait))
		defer cancel()
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("bus: flush: %w", Reconnecting(err))
	}
	return nil
}

// MaxPayload is the server's limit for one message, its headers and data together: the limit the
// client last observed on a connect or reconnect of its connection (maxPayload), read with no lock,
// or the connection's own reading of the server's limit where the client observed none, and 0 for
// a client that holds no connection.
func (c *Client) MaxPayload() int64 {
	if limit := c.maxPayload.Load(); limit > 0 {
		return limit
	}
	if conn := c.Connection(); conn != nil {
		return conn.MaxPayload()
	}
	return 0
}

// AwaitPublication waits for the next message published on subject (wildcards allowed): its
// channel closes at the first such message after AwaitPublication returns, and its function ends
// the wait, after which the channel may never close. It hands out no message. It returns once the
// server holds the subscription that waits (a flush within ctx; one carrying no deadline is bounded
// as Flush bounds it), so a message published after it returns closes the channel. The subscription
// is a core subscription of the client's connection, which nats.go sends again when it reconnects
// that connection in place, and which is no subscription of the client's own registry (Subscribe,
// SubscribeCore): a connection the client dials in place of a closed one does not hold it, so a
// caller bounds its wait by a context of its own. A subject a read cannot filter on is
// ErrInvalidSubject, refused before anything is sent.
func (c *Client) AwaitPublication(ctx context.Context, subject string) (<-chan struct{}, func(), error) {
	named := func(err error) error { return fmt.Errorf("bus: wait for a publication on %s: %w", subject, err) }
	if err := CheckFilterSubject(subject); err != nil {
		return nil, nil, named(err)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return nil, nil, named(err)
	}
	published := make(chan struct{})
	var once sync.Once
	sub, err := conn.Subscribe(subject, func(*nats.Msg) { once.Do(func() { close(published) }) })
	if err != nil {
		return nil, nil, named(Reconnecting(err))
	}
	stop := func() { _ = sub.Unsubscribe() }
	if err := sub.AutoUnsubscribe(1); err != nil {
		stop()
		return nil, nil, named(Reconnecting(err))
	}
	if err := c.Flush(ctx); err != nil {
		stop()
		return nil, nil, named(err)
	}
	return published, stop, nil
}
