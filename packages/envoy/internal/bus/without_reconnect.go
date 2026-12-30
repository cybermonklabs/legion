package bus

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
)

// ErrConnectionEnded is the answer of a request on a client made with WithoutReconnect whose
// connection is down or dropped under it, and that request changed nothing on the server: it was never
// sent, or it is one that the bus knows for a read. No retry on the same client can succeed. Any
// other request that was sent and had no answer before the drop answers ErrUnacknowledged instead,
// since the server may have done it: a write, and a request whose subject the bus does not know. It
// never matches ErrRequestLostWithConnection, whose callers wait for a reconnect. WithoutReconnect
// names the calls that keep to this, and says what a call of several requests answers.
var ErrConnectionEnded = errors.New("bus: the client's connection has ended, and a client without reconnect dials no other")

// WithoutReconnect binds a client to its first connection: nats.go does not reconnect it in place, and
// the bus dials no replacement for it on a call or after its close. A caller whose attempt must not
// continue on a later connection, which could reach a store restored since the attempt read it, dials a
// new client instead. Connect and Dial refuse it beside WithConnectInBackground, whose first connection
// nats.go retries in place. Dial's connection is one that nats.go does not reconnect, and nothing more.
//
// These calls send nothing once the connection is down and answer ErrConnectionEnded, and where the
// drop cut off what may have changed the server they answer ErrUnacknowledged: the reads and writes of
// a KeyValue but for ReadHistory and HeldEntries, the stored and the core publishes, and the requests
// through the client (RequestOnConnection, BoundedOnConnection, APIRequester). The others do not keep
// to that:
//   - Pulls, rooms and a request on the client's bare connection (RequestConfirmedOnConn) can tell the
//     caller to wait for a reconnect that never comes (ErrRequestLostWithConnection, ErrReconnecting),
//     and so can a send window (ErrUnavailable).
//   - Subscriptions, watchers, ReadHistory and HeldEntries can answer nats.go's own error, and a read
//     whose watch the drop ended answers an error that does not name the connection.
//   - A write through JS once the connection is down, such as PurgeStream, answers ErrUnacknowledged,
//     though nothing was sent. A method of JS that the bus does not wrap, such as DeleteMsg, answers
//     nats.go's own error, and so does a handle that JS gave before the owner drained or closed the
//     client.
//   - A call of several steps answers for the step that the drop cut off, so a step before it may have
//     changed the server under an ErrConnectionEnded. A caller of one asks for ErrUnacknowledged first,
//     since its answer can match both.
//
// The client runs no credential keeper, WithCredential's or that of the service token the environment
// names: a keeper moves its connection to a later token by a reconnect in place
// (nats.Conn.ForceReconnect), which nats.go makes even on a connection made with no reconnect. So the
// server ends the connection when the login that it admitted ends. The auth service
// (internal/cipher/natscallout) lets one last 15 minutes at most, and 10 for a broker session or the
// operator, however long its token lasts, and less where the token ends sooner. The caller dials another
// before or then.
func WithoutReconnect() DialOption {
	return func(o *connectOpts) { o.withoutReconnect = true }
}

func (c *Client) endsWithItsConnection() bool { return c != nil && c.withoutReconnect }

func (c *Client) connectionReady(ctx context.Context, conn *nats.Conn) error {
	if !c.endsWithItsConnection() {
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

func endedLoss(unsent bool) error {
	if unsent {
		return ErrConnectionEnded
	}
	return unacknowledged(nats.ErrConnectionClosed, true)
}

func namesItsEnd(err error) bool {
	return errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrUnacknowledged)
}

func (c *Client) readConnectionError(err error) error {
	if c.endsWithItsConnection() && (errors.Is(err, ErrConnectionEnded) || closeAnswer(err)) {
		return ErrConnectionEnded
	}
	return err
}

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

func endedWrite[T any](ctx context.Context, kv KeyValue, write func(context.Context) (T, error)) (T, error) {
	if !kv.owner.endsWithItsConnection() {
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
