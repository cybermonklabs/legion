package bus

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
)

// ErrConnectionEnded is the answer of a call on a client made with WithoutReconnect whose
// connection is down or dropped under it, and the call changed nothing on the server: it sent
// nothing, or it was a read. No retry on the same client can succeed. A write sent before the drop
// whose acknowledgement did not come answers ErrUnacknowledged instead, never this. It never
// matches ErrRequestLostWithConnection, whose callers wait for a reconnect.
var ErrConnectionEnded = errors.New("bus: the client's connection has ended, and a client without reconnect dials no other")

// WithoutReconnect binds a client to its first connection: nats.go does not reconnect it in place,
// the bus dials no replacement for it on a call or after its close, and a call made once it is down
// answers ErrConnectionEnded. A caller whose attempt must not continue on a later connection, which
// could reach a store restored since the attempt read it, dials a new client instead. Connect
// refuses it beside WithConnectInBackground, whose first connection nats.go retries in place.
func WithoutReconnect() ConnectOption {
	return clientOption(func(o *connectOpts) { o.withoutReconnect = true })
}

// connectionReady reads conn's status just before a send on a client made with WithoutReconnect:
// nats.go answers nats.ErrConnectionClosed both for a send it refused on a closed connection and
// for a request in flight that the close ended, so only this read tells a write that sent nothing
// from one that may have stored its message. The read waits for nats.go's connection lock, which a
// write to a slow socket holds, so it is made within ctx (readWithin).
func (c *Client) connectionReady(ctx context.Context, conn *nats.Conn) error {
	if !c.withoutReconnect {
		return nil
	}
	status, read := readWithin(ctx, conn.Status)
	if !read {
		return ctx.Err()
	}
	if status != nats.CONNECTED && status != nats.DRAINING_SUBS && status != nats.DRAINING_PUBS {
		return ErrConnectionEnded
	}
	return nil
}

// readConnectionError names err, a read's answer: on a client made with WithoutReconnect a close
// is ErrConnectionEnded whether it came before or during the read, since a read stores nothing.
func (c *Client) readConnectionError(err error) error {
	if c.withoutReconnect && closeAnswer(err) {
		return ErrConnectionEnded
	}
	return Reconnecting(err)
}
