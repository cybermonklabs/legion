// How a request tells that the connection it was sent on can no longer answer it.

package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

// ErrRequestLostWithConnection ends a request whose connection was lost before its answer came:
// nats.go reported the connection the request went out on dropped - reconnecting, disconnected or
// closed - or the client found it replaced by another it dialled, closed, or reconnected in place
// (connWatch). The server drops a request with the connection it came on, and nats.go fails none
// that is waiting for its answer when its connection drops: it fails the pending flushes
// (processOpErr) but leaves its request map and every sync subscription waiting, so such a request
// would otherwise wait out its whole deadline for an answer nothing will send.
//
// It is no answer of the server's. The request may have reached the server and been acted on
// before its answer was lost, so a caller that judges whether a call changed anything counts it
// as unanswered, and a caller that retries sends it again on the connection once that connection
// is back, rather than after a backoff: the failure says nothing about the request itself.
// Client.requestConfirmed returns it (every session consumer call, the stream read behind them
// and the stored-message reads), and so do Client.RequestCore (the send route's connection probe),
// a KV call BoundedOn waits for, a call BoundedOnConnection waits for (roles.Buckets' reads) and a
// JetStream request RequestOnConnection makes (the STREAM.INFO of Client.TakeoverRecords and
// Client.HandoverSuccessors).
//
// A ForceReconnect fails each request in nats.go's request map itself, with nats.ErrDisconnected,
// and leaves the connection open to reconnect in place (nats.go@v1.55.0 nats.go:2664-2678,
// :4962-4966, context.go:69-73): the request is lost with that connection all the same, and
// BoundedOn, BoundedOnConnection and RequestOnConnection answer it with this error
// (cutOffByForceReconnect). A close, and so the replacement that follows one, is the exception.
// nats.go then fails each request in its request map and wakes each sync subscription itself,
// with nats.ErrConnectionClosed, before it reports the close. So each of those callers but
// RequestCore, whose channel subscription a close leaves open, can return nats.ErrConnectionClosed
// for a close, in place of this error.
var ErrRequestLostWithConnection = errors.New("bus: the request was lost with its NATS connection")

// connWatch follows the connection one request, or one pull's requests (SessionPull), went out on,
// to tell a request the server may still answer from one the connection's loss dropped. It reads
// two things beside each other: nats.go's own report of the connection dropped, to a status
// listener of the connection's (life), and the client's connection events (changed).
type connWatch struct {
	client *Client
	// conn is the connection the request goes out on, the client's connection when the watch
	// began (watchConnection).
	conn *nats.Conn
	// life is conn's life when the watch began (connLife): closed at nats.go's first report since
	// then of conn reconnecting, disconnected or closed, which nats.go sends a status listener from
	// inside its own status change, before it runs any callback of that change. So the life ends at
	// a drop while every callback of the connection's is still held behind an earlier one, and its
	// end takes no lock nats.go holds. nil for a watch that follows no connection, and never closed.
	life <-chan struct{}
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

// watchConnection reads the client's connection for a request about to go out on it, and that
// connection's life (lifeOf). The event channel and the life are taken before the reconnect count
// is read, so an event or a drop between them is seen rather than leaving the request waiting on
// an answer the server dropped. An event or a drop before the request is sent, which nats.go then
// refuses or sends on the connection that came back, ends it too: the cost is one request sent
// again, where the cost of missing the event is a wait to the request's deadline. A client with no
// connection answers a watch whose conn is nil, which follows nothing.
func (c *Client) watchConnection() connWatch {
	watch := connWatch{client: c, changed: c.ConnectionChanged()}
	if watch.conn = c.Connection(); watch.conn != nil {
		watch.life = lifeOf(watch.conn).current()
		watch.reconnects = watch.conn.Stats().Reconnects
	}
	return watch
}

// watchConnectionWithin is watchConnection for a request its caller bounds by ctx. The reconnect
// count's read waits for nats.go's connection lock (nats.Conn.Stats), which nats.go holds through
// a reconnect's dial and handshake, and so does the registration of the life's status listener
// on a connection nothing follows yet (lifeOf), so both are made within ctx (readWithin): a read
// that has not answered when ctx ends reports false, and the request sends nothing and answers as
// a wait for a reconnecting connection that ctx ended (reconnectWaitEnded), rather than holding
// its caller until the attempt ends. A ctx that can never end reads it at once on the caller's
// goroutine.
func (c *Client) watchConnectionWithin(ctx context.Context) (connWatch, bool) {
	return readWithin(ctx, c.watchConnection)
}

// lost reports whether the watched request is lost: nats.go has reported its connection dropped
// since the watch began (life), or a connection event of the client (ConnectionChanged) found it
// lost (lostAtEvent). The life is read first, so a drop ends the request at nats.go's report of
// it, whether or not the client's disconnect callback has run. An event that left the request
// unlost is none of its connection's losses: a late callback of a drop and reconnect nats.go had
// finished before the watch began, or an event of a connection the client dialled beside it. The
// watch goes on past such an event, on the next channel, which it takes before it reads the
// connection: the event after it closes no channel when none is taken
// (Client.connectionChangedLocked), so a channel taken after a read that found the connection
// unchanged could miss it and wait on for an event that has already come.
func (w *connWatch) lost() bool {
	for {
		if !lifeCurrent(w.life) {
			return true
		}
		select {
		case <-w.changed:
		default:
			return false
		}
		w.changed = w.client.ConnectionChanged()
		if w.lostAtEvent(nil) {
			return true
		}
	}
}

// lostRequest reports whether the watched request is lost: the connection it went out on can no
// longer answer it, because the server drops the request when that connection drops, which ends
// its life and leaves it not connected, when it is replaced by another the client dialled, when it
// is closed, and when it reconnects in place, which leaves the connection the same one and moves
// its reconnect count. A disconnect alone ends the request: nats.go's report of the drop ends it,
// not the reconnect that follows. A pull or a request sent again while the server still held the
// one the drop cut off would draw the server's answer to both, a message it delivered to the
// lost pull waiting out the consumer's ack wait; so a caller that answers the loss by sending
// again sends nothing before the reconnect (R4), by when the server has dropped the old
// connection's requests with it. Its reads of the connection's state wait for nats.go's connection
// lock, which nats.go holds through a reconnect's dial and handshake, so a watch makes them beside
// the life (lostAtEvent).
func (w *connWatch) lostRequest() bool {
	return !lifeCurrent(w.life) || w.client.Connection() != w.conn || !w.conn.IsConnected() ||
		w.conn.Stats().Reconnects != w.reconnects
}

// lostAtEvent is lostRequest read at a connection event, on a goroutine of its own, beside the
// life: it reports the first of the read's answer and the life's end, which is the loss, and false
// when done closes first. A drop's event comes after nats.go's report of it, and nats.go may hold
// its connection lock for the reconnect's handshake by the time the read takes that lock, so a
// read made on the watch's own goroutine would keep a request the drop ended waiting for the
// handshake's end. A read left waiting goes on until nats.go lets the lock go; it reads a copy of
// the watch, so nothing it reads changes under it.
func (w *connWatch) lostAtEvent(done <-chan struct{}) bool {
	watch := *w
	read := make(chan bool, 1)
	go func() { read <- watch.lostRequest() }()
	select {
	case lost := <-read:
		return lost
	case <-w.life:
		return true
	case <-done:
		return false
	}
}

// bound returns ctx ended, with ErrRequestLostWithConnection as its cause (lostWithConnection),
// as soon as the watched request is lost, and the func that releases the goroutine watching for
// that, which the caller defers. A wait that takes no channel but a context - a sync
// subscription's NextMsgWithContext, a JetStream request handed a context (RequestOnConnection) -
// waits on it to end at the loss rather than at ctx's deadline, and so does a wait that must read
// no state of nats.go's itself (boundedBeside, the wait of BoundedOn and BoundedOnConnection),
// since the loss is read here: at the end of the life, or at a connection event that found the
// request lost (lostAtEvent). After each event it wakes on it takes the next channel before it
// reads the connection, as lost does, so an event between the two is seen.
func (w connWatch) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	go func() {
		for {
			select {
			case <-bounded.Done():
				return
			case <-w.life:
				cancel(ErrRequestLostWithConnection)
				return
			case <-w.changed:
			}
			w.changed = w.client.ConnectionChanged()
			if w.lostAtEvent(bounded.Done()) {
				cancel(ErrRequestLostWithConnection)
				return
			}
		}
	}()
	return bounded, func() { cancel(nil) }
}

// lostWithConnection reports whether ctx, a context bound returned, ended because the request it
// watched was lost with its connection.
func lostWithConnection(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrRequestLostWithConnection)
}

// cutOffByForceReconnect reports whether err is nats.go's answer for a request its connection's
// ForceReconnect cut off. ForceReconnect closes the reply channel of each request in nats.go's
// request map (clearPendingRequestCalls) before it reports the connection reconnecting, and a
// request whose channel closed while the connection is not closed answers nats.ErrDisconnected
// (nats.go@v1.55.0 nats.go:2664-2678, :4962-4966, context.go:69-73); nothing else answers a
// request so. The connection reconnects in place, and the server drops the request with the
// connection it came on, so the request is lost with it.
func cutOffByForceReconnect(err error) bool {
	return errors.Is(err, nats.ErrDisconnected)
}

// errJetStreamCallLost is the loss a JetStream call waited for by boundedBeside or
// RequestOnConnection answers.
var errJetStreamCallLost = fmt.Errorf("bus: a JetStream call: %w", ErrRequestLostWithConnection)
