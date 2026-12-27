package bus

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
)

// ErrConnectionEnded is the answer of a call on a client made with WithoutReconnect whose
// connection is down or dropped under it, and the call changed nothing on the server: it was never
// sent, or it is one that the bus knows for a read. No retry on the same client can succeed. Any
// other call that was sent and had no answer before the drop answers ErrUnacknowledged instead,
// since the server may have done it: a write, and a request whose subject the bus does not know. It
// never matches ErrRequestLostWithConnection, whose callers wait for a reconnect.
var ErrConnectionEnded = errors.New("bus: the client's connection has ended, and a client without reconnect dials no other")

// WithoutReconnect binds a client to its first connection: nats.go does not reconnect it in place,
// the bus dials no replacement for it on a call or after its close, and a call made once it is down
// answers ErrConnectionEnded. A caller whose attempt must not continue on a later connection, which
// could reach a store restored since the attempt read it, dials a new client instead. Connect
// refuses it beside WithConnectInBackground, whose first connection nats.go retries in place.
//
// Two kinds of call answer nats.go's own error in place of the bus's, which says nothing about what
// the server did: a method of JS that the bus does not wrap, such as DeleteMsg, and any method of a
// handle that JS gave before the owner closed the client.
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

// endedLoss is the answer of a call that the end of its connection cut off on a client made with
// WithoutReconnect.
func endedLoss(unsent bool) error {
	if unsent {
		return ErrConnectionEnded
	}
	return unacknowledged(nats.ErrConnectionClosed, true)
}

// namesItsEnd reports whether err already says what the end of the connection did to its call.
func namesItsEnd(err error) bool {
	return errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrUnacknowledged)
}

// readConnectionError names err, a read's answer: on a client made with WithoutReconnect a close is
// ErrConnectionEnded whether it came before the read or during it, since a read stores nothing.
func (c *Client) readConnectionError(err error) error {
	if c != nil && c.withoutReconnect && (errors.Is(err, ErrConnectionEnded) || closeAnswer(err)) {
		return ErrConnectionEnded
	}
	return err
}

// readRequests are the requests of the JetStream API that change nothing on the server.
var readRequests = []string{
	"INFO", "STREAM.INFO.", "STREAM.NAMES", "STREAM.LIST", "STREAM.MSG.GET.", "DIRECT.GET.",
	"CONSUMER.INFO.", "CONSUMER.NAMES.", "CONSUMER.LIST.",
}

func isReadRequest(subject string) bool {
	call, api := strings.CutPrefix(subject, "$JS.API.")
	return api && slices.ContainsFunc(readRequests, func(read string) bool {
		return call == read || strings.HasSuffix(read, ".") && strings.HasPrefix(call, read)
	})
}

// endedWrite makes write, a write to kv's bucket. On a client made with WithoutReconnect whose
// connection has ended it sends nothing and answers ErrConnectionEnded, and a write that the end cut
// off answers ErrUnacknowledged, since the bucket may hold it.
func endedWrite[T any](ctx context.Context, kv KeyValue, write func(context.Context) (T, error)) (T, error) {
	if kv.owner == nil || !kv.owner.withoutReconnect {
		return write(ctx)
	}
	if err := kv.owner.connectionReady(ctx, kv.Conn()); err != nil {
		var zero T
		return zero, err
	}
	value, err := write(ctx)
	if closeAnswer(err) && !namesItsEnd(err) {
		err = endedLoss(false)
	}
	return value, err
}
