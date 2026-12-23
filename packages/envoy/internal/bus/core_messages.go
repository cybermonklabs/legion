// Core messages a service sends and waits for on the client's connection, outside any stream:
// Send hands one to the connection, Flush confirms the Sends made before it on the connection it
// flushes, ObservedMaxPayload is the server's limit for one, and AwaitPublication waits for the
// next one published on a subject. The catch-up service sends a run's frames back to back and
// confirms them with one flush before its answer, and wakes a waiting read at the next
// notification on the subject it reads.

package bus

import (
	"cmp"
	"context"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
)

// Send hands msg, a core message with headers, to the connection and returns: it waits for no
// flush, so a run of frames costs no round trip each. Flush confirms the Sends made before it on
// the connection it flushes. A subject NATS does not accept is ErrInvalidSubject or ErrTooLarge,
// and a message past the server's max payload ErrTooLarge, each refused before anything is sent; a
// send nats.go refuses while it reconnects the connection is ErrReconnecting, and nothing of it is
// sent later. msg is left as it came.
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
		return fmt.Errorf("bus: send on %s: %w", msg.Subject, c.readConnectionError(c.refused(err, out)))
	}
	return nil
}

// Flush waits for the server to answer a ping sent after every message the client's connection
// holds, so every Send made before it on that connection, since nats.go last reconnected it, has
// reached the server once it returns nil. It confirms nothing of a Send made on a connection the
// client has since replaced with one it dialled, or before nats.go reconnected the connection in
// place: such a Send may have been lost with that connection. ctx bounds the wait; one carrying no
// deadline is bounded by the client's request wait, or nats.go's own ten seconds (flushWait) for a
// client that set none. A flush nats.go refuses while it reconnects the connection is
// ErrReconnecting: a Send before it may not have reached the server.
func (c *Client) Flush(ctx context.Context) error {
	conn, err := c.liveConnection()
	if err != nil {
		return fmt.Errorf("bus: flush: %w", err)
	}
	ctx, cancel := c.flushBound(ctx)
	defer cancel()
	if err := conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("bus: flush: %w", c.readConnectionError(err))
	}
	return nil
}

// flushBound is ctx, bounded by the client's request wait, or nats.go's own ten seconds
// (flushWait) for a client that set none, where ctx carries no deadline: nats.go refuses a flush
// under a context with none.
func (c *Client) flushBound(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, cmp.Or(c.requestWait, flushWait))
}

// ObservedMaxPayload is the server's limit for one message, its headers and data together: the
// limit the client last observed on a connect or reconnect of its connection (maxPayload), read
// with no lock, or the connection's own reading of the server's limit where the client observed
// none, and 0 for a client that holds no connection.
func (c *Client) ObservedMaxPayload() int64 {
	if limit := c.maxPayload.Load(); limit > 0 {
		return limit
	}
	if conn := c.Connection(); conn != nil {
		return conn.MaxPayload()
	}
	return 0
}

// AwaitPublication waits for the next message published on subject (wildcards allowed). It hands
// out no message: its channel closes at the first of three ends, each of which its caller answers
// by reading again what it waited for, and waiting again.
//   - The next publication: the first such message after AwaitPublication returns.
//   - The subscription's end with its connection: the connection closes, or the client replaces
//     it with one it dials. The subscription is a core subscription of that connection and no
//     subscription of the client's own registry (Subscribe, SubscribeCore), so a connection the
//     client dials in place of a closed one does not hold it.
//   - A reconnect of the connection in place: nats.go sends the subscription again on it, but
//     nothing published while the connection was down was delivered to it.
//
// A disconnect alone ends nothing: the wait ends at the reconnect or the close that follows it,
// the first moment its caller can wait again (connWatch.lostRequest). Its function ends the wait
// with its channel open, and the channel stays open after it.
//
// It returns once the server holds the subscription that waits (a flush), so a message published
// after it returns closes the channel. It reads the client's connection before it subscribes, so
// a connection event between that read and the subscribe closes the channel too, at the cost of
// one read again. A call made while nats.go reconnects the client's connection, or while the
// client replaces a closed one, first waits for the connection (ensureConnWithContext) and
// subscribes on the one it gets. ctx bounds the call, the wait for the connection and the flush;
// one carrying no deadline is bounded as Flush bounds it, and a wait for the connection that ctx
// ends is ErrReconnecting with ctx's error. A subject a read cannot filter on is
// ErrInvalidSubject, refused before anything is sent.
func (c *Client) AwaitPublication(ctx context.Context, subject string) (<-chan struct{}, func(), error) {
	named := func(err error) error { return fmt.Errorf("bus: wait for a publication on %s: %w", subject, err) }
	if err := CheckFilterSubject(subject); err != nil {
		return nil, nil, named(err)
	}
	ctx, cancel := c.flushBound(ctx)
	defer cancel()
	if err := c.ensureConnWithContext(ctx); err != nil {
		return nil, nil, named(err)
	}
	watch, read := c.watchConnectionWithin(ctx)
	if !read {
		return nil, nil, named(reconnectWaitEnded(ctx))
	}
	conn := watch.conn
	lost, release := watch.bound(context.Background())
	published := make(chan struct{})
	var mu sync.Mutex
	ended := false
	// end ends the wait once, closing its channel where wake is set, and lets its watch go.
	end := func(wake bool) {
		mu.Lock()
		if !ended {
			ended = true
			if wake {
				close(published)
			}
		}
		mu.Unlock()
		release()
	}
	context.AfterFunc(lost, func() {
		if lostWithConnection(lost) {
			end(true)
		}
	})
	sub, err := conn.Subscribe(subject, func(*nats.Msg) { end(true) })
	if err != nil {
		end(false)
		return nil, nil, named(Reconnecting(err))
	}
	stop := func() {
		end(false)
		_ = sub.Unsubscribe()
	}
	if err := sub.AutoUnsubscribe(1); err != nil {
		stop()
		return nil, nil, named(Reconnecting(err))
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		stop()
		return nil, nil, named(Reconnecting(err))
	}
	return published, stop, nil
}
