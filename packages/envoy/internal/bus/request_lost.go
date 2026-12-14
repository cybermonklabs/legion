// How a request tells that the connection it was sent on can no longer answer it.

package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
)

// ErrRequestLostWithConnection ends a request whose connection was lost before its answer came:
// the connection the request went out on was replaced by another the client dialled, was closed,
// or reconnected in place (connWatch.lostRequest). The caller can no longer tell whether that
// answer will come. The server does not drop the request with the connection it came on: it holds
// that connection's subscriptions, and with them the route of a reply and a waiting pull request,
// until it reads the connection's close, so an answer it sends meanwhile can go into a socket
// nobody reads. And nats.go fails none that is waiting for its answer when its connection drops:
// it fails the pending flushes (processOpErr) but leaves its request map and every sync
// subscription waiting, so such a request would otherwise wait out its whole deadline for an
// answer that may never come.
//
// It is no answer of the server's. The request may have reached the server and been acted on
// before its answer was lost, so a caller that judges whether a call changed anything counts it
// as unanswered, and a caller that retries sends it again on the connection that came back, at
// once rather than after a backoff: the failure says nothing about the request itself.
// Client.requestConfirmed returns it, and so do Client.RequestCore (the send route's connection
// probe), a KV call BoundedOn waits for, a call BoundedOnConnection waits for (roles.Buckets'
// reads) and a JetStream request RequestOnConnection or RequestOnConnectionWithoutWait makes.
//
// A close, and so the replacement that follows one, is the exception. nats.go then fails each
// request in its request map and wakes each sync subscription itself, with
// nats.ErrConnectionClosed, before it runs the close callback the watch hears. A ForceReconnect
// fails each request in the request map too, with nats.ErrDisconnected, since it leaves the
// connection open (nats.go@v1.55.0 nats.go:4962-4966, context.go:69-73). So each of those callers
// but RequestCore, whose channel subscription a close leaves open, can return
// nats.ErrConnectionClosed for a close and a request in the request map nats.ErrDisconnected for a
// ForceReconnect, in place of this error.
var ErrRequestLostWithConnection = errors.New("bus: the request was lost with its NATS connection")

// connWatch follows the connection one request, or one pull's requests (SessionPull), went out on,
// to tell a request the server may still answer from one a connection event dropped.
type connWatch struct {
	client *Client
	// conn is the connection the request goes out on, the client's connection when the watch
	// began (watchConnection).
	conn *nats.Conn
	// reconnects is conn's reconnect count when the watch began (nats.Conn.Stats): the count
	// moves on a reconnect in place, which drops the request while the connection stays the same
	// one.
	reconnects uint64
	// changed is the client's connection-event channel (Client.ConnectionChanged), taken before
	// conn was read, so an event between the two closes it, and taken again after each event the
	// watch wakes on before the watch reads the connection again (lost, bound), for the same
	// reason. Only the one goroutine that waits on the watch reads or replaces it.
	changed <-chan struct{}
}

// watchConnection reads the client's connection for a request about to go out on it. The event
// channel is taken before the connection and its reconnect count are read, so an event between
// the two is seen rather than leaving the request waiting on an answer the server dropped. An
// event before the request is sent, which nats.go then sends on the connection that came back,
// ends it too: the cost is one request sent again, where the cost of missing the event is a wait
// to the request's deadline. A client with no connection answers a watch whose conn is nil.
func (c *Client) watchConnection() connWatch {
	watch, _ := c.watchConnectionContext(context.Background())
	return watch
}

func (c *Client) watchConnectionWithin(ctx context.Context) (connWatch, bool) {
	return readWithin(ctx, c.watchConnectionContext)
}

func (c *Client) watchConnectionContext(ctx context.Context) (connWatch, error) {
	watch, err := c.watchSnapshot(ctx)
	if err != nil || watch.conn == nil {
		return watch, err
	}
	state, err := watch.conn.ConnectionStateWithContext(ctx)
	watch.reconnects = state.Reconnects
	return watch, err
}

func (c *Client) watchSnapshot(ctx context.Context) (connWatch, error) {
	if err := c.lockWatch(ctx); err != nil {
		return connWatch{}, err
	}
	defer c.mu.Unlock()
	return connWatch{client: c, changed: c.connChangedLocked(), conn: c.Conn}, nil
}

// Close and Drain can hold the client mutex during native transport work too.
// Cancellation must cover that acquisition before a watch can be joined.
func (c *Client) lockWatch(ctx context.Context) error {
	if ctx.Done() == nil {
		c.mu.Lock()
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.mu.TryLock() {
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return err
		}
		return nil
	}
	timer := time.NewTimer(time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if err := ctx.Err(); err != nil {
				return err
			}
			if c.mu.TryLock() {
				if err := ctx.Err(); err != nil {
					c.mu.Unlock()
					return err
				}
				return nil
			}
			timer.Reset(time.Millisecond)
		}
	}
}

// lockWithin takes the client mutex for a connection wait bounded by ctx. A free mutex is taken
// whatever ctx's state, so a wait whose ctx has ended still reaches the read that answers within
// its floor (readWithin). A held one is waited for only until ctx ends (lockWatch).
func (c *Client) lockWithin(ctx context.Context) error {
	if c.mu.TryLock() {
		return nil
	}
	return c.lockWatch(ctx)
}

// lost reports whether a connection event of the client (ConnectionChanged) has dropped the
// watched request. An event that left the request's connection the client's current one, open,
// and with its reconnect count unmoved is none of the request's (lostRequest): it is a disconnect
// the reconnect has not followed yet, or the moment between a reconnect nats.go has installed,
// which the watch read, and the callback that reports it. The watch goes on past such an event,
// on the next channel, which it takes before it reads the connection: the reconnect that follows
// a disconnect closes no channel when none is taken (Client.connectionChangedLocked), so a channel
// taken after a read that found the connection still unchanged could miss it and wait on for an
// event that has already come.
func (w *connWatch) lost() bool {
	for {
		select {
		case <-w.changed:
		default:
			return false
		}
		if w.lostRequest() {
			return true
		}
		w.client.watchWentOnForTest()
	}
}

// lostRequest reports whether the watched request is lost: the connection it went out on was
// replaced by another the client dialled, was closed, or reconnected in place, which leaves the
// connection the same one and moves its reconnect count. The server holds the old connection's
// subscriptions, and with them the route of a reply and a waiting pull request, until it reads
// that connection's close, so the caller cannot tell whether an answer will reach it. A
// disconnect alone ends no request: it ends at the reconnect that follows, which is the first
// moment the caller can send it again. A pull ended at the disconnect could have its caller
// publish or pull while the server still held that request on the connection that was only down,
// and a message the server delivered to it would wait out the consumer's ack wait; the server can
// still hold it after the reconnect, through the old connection's subscription, which is why the
// relay's restart after such a pull does not keep a consumer the server holds a waiting request
// for (SessionConsumers.RestartAtFloorDroppingRequests).
func (w *connWatch) lostRequest() bool {
	lost, _ := w.lostRequestWithin(context.Background())
	return lost
}

func (w *connWatch) lostRequestWithin(ctx context.Context) (bool, bool) {
	now, err := w.client.watchSnapshot(ctx)
	if err != nil {
		return false, false
	}
	w.changed = now.changed
	if now.conn != w.conn {
		return true, true
	}
	state, err := w.conn.ConnectionStateWithContext(ctx)
	return state.Status == nats.CLOSED || state.Reconnects != w.reconnects, err == nil
}

func (w connWatch) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-bounded.Done():
				return
			case <-w.changed:
			}
			lost, answered := w.lostRequestWithin(bounded)
			if !answered {
				return
			}
			if lost {
				cancel(ErrRequestLostWithConnection)
				return
			}
			w.client.watchWentOnForTest()
		}
	}()
	return bounded, func() {
		cancel(nil)
		<-done
	}
}

// watchWentOnForTest runs the client's watchWentOn test hook, when one is set, on a watch that
// has taken its next channel after an event that left its request unlost (lost, bound). Nothing
// outside a test sets it.
func (c *Client) watchWentOnForTest() {
	if c.watchWentOn != nil {
		c.watchWentOn()
	}
}

// lostWithConnection reports whether ctx, a context bound returned, ended because the request it
// watched was lost with its connection.
func lostWithConnection(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrRequestLostWithConnection)
}

// sentNothingWhileDown reports whether err, a request's answer while ctx runs, is a send nats.go
// refused because the request's connection was down as the request was about to go out: nats.go
// refuses every send while it reconnects a connection (nats.ErrReconnectBufExceeded, the client
// keeping no reconnect buffer, and nats.ErrConnectionReconnecting). The server holds nothing of
// such a request, so requestConfirmed, RequestCore and RequestOnConnection answer it as a request
// made while the connection is down: they wait for the connection within ctx and send it once it
// is back.
func sentNothingWhileDown(ctx context.Context, err error) bool {
	return ctx.Err() == nil && (errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting))
}
