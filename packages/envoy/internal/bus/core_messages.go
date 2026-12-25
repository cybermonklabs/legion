// Core messages a service sends on the client's connection, outside any stream: Send hands one to
// the connection, Flush confirms the Sends made before it on the connection it flushes, and
// ObservedMaxPayload is the server's limit for one. The catch-up service sends a run's frames back
// to back and confirms them with one flush before its answer.

package bus

import (
	"cmp"
	"context"
	"fmt"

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
