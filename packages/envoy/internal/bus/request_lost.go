// How a request tells that the connection it was sent on can no longer answer it.

package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// ErrRequestLostWithConnection ends a request whose connection was lost before its answer came:
// nats.go closed a socket of the connection the request went out on (its loss epoch,
// severableDialer) or reported that connection dropped - reconnecting, disconnected or closed - or
// the client found it replaced by another it dialled, closed, or reconnected in place
// (connWatch). The caller can no longer tell whether that answer will come. The server does not
// drop the request with the connection it came on: it holds that connection's subscriptions, and
// with them the route of a reply and a waiting pull request, until it reads the connection's close,
// so an answer it sends meanwhile can go into a socket nobody reads. And nats.go fails none that is
// waiting for its answer when its connection drops: it fails the pending flushes (processOpErr) but
// leaves its request map and every sync subscription waiting, so such a request would otherwise
// wait out its whole deadline for an answer that may never come.
//
// It is no answer of the server's. The request may have reached the server and been acted on
// before its answer was lost, so a caller that judges whether a call changed anything counts it
// as unanswered, and a caller that retries sends it again on the connection once that connection
// is back, rather than after a backoff: the failure says nothing about the request itself.
// Client.requestConfirmed returns it, and so do its form for a connection no bus client owns
// (RequestConfirmedOnConn: the operator's records copy, internal/bus/kvrecords, and the key list
// of a KeyValue no client owns), Client.RequestCore (the send route's connection probe), a KV call
// BoundedOn waits for, a call BoundedOnConnection waits for (roles.Buckets' reads), a JetStream
// request RequestOnConnection or RequestOnConnectionWithoutWait makes, and every request the bus's
// own places wait for beside the watch of a client's connection: each method of a legacy JetStream
// context the bus builds (namedRequests, refusalReads) but the durable bind's Subscribe, on every
// context but the stream ensure's, whose requests keep their own bounds (unwatchedJetStream), the
// role lane's forward (Client.StartRequestStoredTo, PendingForward.Wait), each KeyValue call that
// waits on the server (Get, GetRevision, Put, PutString, Create, Update, Delete, Purge, Status,
// ReadStreamState, StoredKeys' pages and tooLarge's read of the stream), the open of a KeyValue's
// jetstream handle (wrapKeyValue) and a watcher's stop (KeyWatcher.Stop). Rooms.Request returns it
// too, at a replacement or a close of its running client's connection alone: a drop and a reconnect
// in place keep its wait.
//
// Each of them answers it as a connectionLost, which names the client whose reconnect a retry
// waits for (Reconnected), none for the form no client owns, whether the request was sent
// (RequestUnsent), the connection of the bucket handle whose call it ended (onHandle), and
// nats.go's own answer where it gave one. On the session consumers' client a
// request made while its connection is down answers it too, at once and unsent (withLossAtOnce,
// connForRequest). A close of a running client's connection is such a loss, and so is a
// ForceReconnect: nats.go fails each request in its request map, and wakes each sync
// subscription, with nats.ErrConnectionClosed after a close and nats.ErrDisconnected after a
// ForceReconnect, before it reports the event (nats.go@v1.55.0 nats.go:2664-2678, :4962-4966,
// :6265, context.go:69-73),
// and a helper waiting for the request's answer reads that answer as the loss once the connection
// was lost (closedUnder, lossOf), so such a wait never ends with nats.ErrConnectionClosed on a
// running client; nor does the flush of a request's confirmed publish, which nats.go fails with
// that error at a drop or a close, or, sent once nats.go has begun to reconnect, keeps for the
// connection that comes back, and which the request's watch ends at the loss
// (publishConfirmedOn), nor a call of a KeyValue's or a KeyWatcher's on a handle of a connection
// the running client has replaced, which is the loss, unsent when the replacement came before the
// call (watchedOn): reconnect hooks move the client's stores' handles to the new connection, and
// Reconnected waits for a hook run before the retry.
// If that run fails before moving a handle, the retry can answer the loss again.
// Two closes are not losses and stay nats.go's nats.ErrConnectionClosed, which callers read as
// lasting: a client's own stop (Close, Drain), which recovers nothing (lostOrClosed), and a close
// answer for a JetStream context's request on a connection the client has replaced, read while the
// client's connection is connected and has not reconnected since the request began, which no
// retry on the client's connection answers.
var ErrRequestLostWithConnection = errors.New("bus: the request was lost with its NATS connection")

// connWatch follows the connection one request, or one pull's requests (SessionPull), went out on,
// to tell a request the server may still answer from one the connection's loss dropped. It reads,
// beside each other: the connection's loss epoch (epoch), which the first close nats.go makes of a
// socket of the connection after the watch began closes; nats.go's own report of the connection
// dropped, to a status listener of the connection's (life); the connection's close for good (quit);
// the client's stop (stop); and the client's connection events (changed).
type connWatch struct {
	client *Client
	// conn is the connection the request goes out on, the client's connection when the watch
	// began (watchConnection).
	conn *nats.Conn
	// epoch is conn's loss epoch when the watch began (captureOf): closed at the first close nats.go
	// makes, since then, of a socket of conn, which for a running client is the loss of what conn
	// carried (severableDialer). It is loaded with no lock of nats.go's, and nothing sits between
	// nats.go's close and the channel, so a drop ends the request at the drop whatever the life's
	// drain or nats.go's lock does meanwhile. nil for a connection the bus did not dial, and for a
	// watch that follows no connection: never closed.
	epoch <-chan struct{}
	// life is conn's life when the watch began (connLife): closed at nats.go's first report since
	// then of conn reconnecting, disconnected or closed, which nats.go sends a status listener from
	// inside its own status change, before it runs any callback of that change. So the life ends at
	// a drop while every callback of the connection's is still held behind an earlier one, and its
	// end takes no lock nats.go holds. nil for a watch that follows no connection, and never closed.
	life <-chan struct{}
	// quit is closed once conn is closed for good (connLife.quit): at nats.go's CLOSED report to the
	// life's drain, or at the life's own check that reads it closed. It ends a request on a
	// connection that nats.go closed with no socket to close, so no epoch moved: a close made while
	// nats.go waits between reconnect attempts. nil for a watch that follows no connection.
	quit <-chan struct{}
	// stop is closed when the client's own stop closes conn (Client.connClosing): by Close at once,
	// and by Drain only once its deliveries and drain hooks have made their requests over the live
	// connection. A request that the owner's close cut off answers nats.ErrConnectionClosed
	// (lostOrClosed, which reads the client's stop). nil for a connection no client owns.
	stop <-chan struct{}
	// reconnects is conn's reconnect count when the watch began (nats.Conn.Stats): the count
	// moves on a reconnect in place, which drops the request while the connection stays the same
	// one.
	reconnects uint64
	// changed is the client's connection-event channel (Client.ConnectionChanged), taken before
	// conn was read, so an event between the two closes it, and taken again after each event the
	// watch wakes on before the watch reads the connection again (lost, bound), for the same
	// reason. Only the one goroutine that waits on the watch reads or replaces it.
	changed <-chan struct{}
	// downStart marks a watch taken after a read found conn down, nats.go connecting or
	// reconnecting it, for a request it then makes (RequestOnConnectionWithoutWait): a watch of the
	// epoch loaded after that read, quit and stop alone, with no life, events or count, which a
	// drop from before the read would end. Its reading of a close answer differs (closedUnder).
	downStart bool
}

// watchConnection reads the client's connection for a request about to go out on it, and that
// connection's loss epoch (captureOf), life (lifeOf) and close for good. The event channel, the
// epoch and the life are taken before the reconnect count is read, so an event or a drop between
// them is seen rather than leaving the request waiting on an answer the server dropped. An event or
// a drop before the request is sent, which nats.go then refuses or sends on the connection that
// came back, ends it too: the cost is one request sent again, where the cost of missing the event
// is a wait to the request's deadline. A client with no connection answers a watch whose conn is
// nil, which follows nothing.
func (c *Client) watchConnection() connWatch {
	watch := connWatch{client: c, changed: c.ConnectionChanged(), stop: c.connClosing}
	if watch.conn = c.Connection(); watch.conn != nil {
		watch.epoch, _ = captureOf(watch.conn)
		life := lifeOf(watch.conn)
		watch.life, watch.quit = life.current(), life.quit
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
// goroutine. A request whose caller holds a lock across it (lockHeld) gives the reads
// ConnLockWait at most (readHeldWithin), as its wait for the connection gives its read of the
// status (connForRequest): a read that has not answered by then reports false while ctx runs on,
// and the request answers the loss, unsent (unreadBeforeSend), rather than holding that lock until
// the attempt ends.
func (c *Client) watchConnectionWithin(ctx context.Context) (connWatch, bool) {
	return readHeldWithin(ctx, c.lockHeld(ctx), c.watchConnection)
}

// unreadBeforeSend is the answer of a request under ctx whose read of its connection's state before
// its send did not answer (watchConnectionWithin, readHeldWithin): once ctx has ended, the wait for
// a reconnecting connection that ctx ended (reconnectWaitEnded); while ctx runs, which is a read a
// request whose caller holds a lock gave ConnLockWait, the loss, unsent, as connForRequest answers
// a connection whose status read did not answer in that time (lostOrClosed).
func (c *Client) unreadBeforeSend(ctx context.Context) error {
	if ctx.Err() != nil {
		return reconnectWaitEnded(ctx)
	}
	return c.lostOrClosed(nil, true)
}

// lost reports whether the watched request is lost: a socket of its connection has closed since
// the watch began (epoch), nats.go has reported its connection dropped (life) or closed for good
// (quit), the client has stopped (stop), or a connection event of the client (ConnectionChanged)
// found it lost (lostAtEvent). The epoch and the life are read first, so a drop ends the request at
// nats.go's close of the socket or its report of it, whether or not the client's disconnect
// callback has run. An event that left the request unlost is none of its connection's losses: a
// late callback of a drop and reconnect nats.go had finished before the watch began, or an event of
// a connection the client dialled beside it. The watch goes on past such an event, on the next
// channel, which it takes before it reads the connection: the event after it closes no channel
// when none is taken (Client.connectionChangedLocked), so a channel taken after a read that found
// the connection unchanged could miss it and wait on for an event that has already come.
func (w *connWatch) lost() bool {
	for {
		if w.ended() {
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

// ended reports whether a signal of the watch that needs no read of nats.go's state has fired: the
// connection's loss epoch, its life, its close for good or the client's stop. A nil channel never
// fires.
func (w *connWatch) ended() bool {
	return !lifeCurrent(w.life) || closedNow(w.epoch) || closedNow(w.quit) || closedNow(w.stop)
}

// closedNow reports whether ch is closed, without waiting; a nil ch is never closed.
func closedNow(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// lostRequest reports whether the watched request is lost: the connection it went out on dropped,
// which ends its life and leaves it not connected, was replaced by another the client dialled, was
// closed, or reconnected in place, which leaves the connection the same one and moves its
// reconnect count. The server holds the old connection's subscriptions, and with them the route of
// a reply and a waiting pull request, until it reads that connection's close, so the caller cannot
// tell whether an answer will reach it. A disconnect alone ends the request: nats.go's report of
// the drop ends it, not the reconnect that follows. A pull or a request sent again while the
// server still held the one the drop cut off would draw the server's answer to both, a message it
// delivered to the lost pull waiting out the consumer's ack wait; so a caller that answers the loss
// by sending again sends nothing before the reconnect. The server can still hold the old request
// after the reconnect, through the old connection's subscription, which is why the relay's restart
// after such a pull does not keep a consumer the server holds a waiting request for
// (SessionConsumers.RestartAtFloorDroppingRequests). Its reads of the connection's state wait for
// nats.go's connection lock, which nats.go holds through a reconnect's dial and handshake, so a
// watch makes them beside the life (lostAtEvent).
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
	case <-w.epoch:
		return true
	case <-w.quit:
		return true
	case <-w.stop:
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
// since the loss is read here: at a close of a socket of the connection (epoch), at the end of the
// life, at the connection's close for good (quit), at the client's stop (stop), or at a connection
// event that found the request lost (lostAtEvent). The cause is the loss in each case; the
// request's answer reads the client's stop when it classifies it (lostOrClosed), so a stop answers
// nats.ErrConnectionClosed. After each event it wakes on it takes the next channel before it reads
// the connection, as lost does, so an event between the two is seen.
func (w connWatch) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	go func() {
		for {
			select {
			case <-bounded.Done():
				return
			case <-w.epoch:
			case <-w.life:
			case <-w.quit:
			case <-w.stop:
			case <-w.changed:
				w.changed = w.client.ConnectionChanged()
				if !w.lostAtEvent(bounded.Done()) {
					continue
				}
			}
			if bounded.Err() == nil {
				w.client.lifeEndGateForTest()
				cancel(ErrRequestLostWithConnection)
			}
			return
		}
	}()
	return bounded, func() { cancel(nil) }
}

// lifeEndGateForTest runs the client's lifeEndGate test hook, when one is set, right before a
// watch ends its request at the loss of its connection (bound). Nothing outside a test sets it. A
// watch of a connection no client owns (RequestConfirmedOnConn) has a nil client, and runs none.
func (c *Client) lifeEndGateForTest() {
	if c != nil && c.lifeEndGate != nil {
		c.lifeEndGate()
	}
}

// lostWithConnection reports whether ctx, a context bound returned, ended because the request it
// watched was lost with its connection.
func lostWithConnection(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrRequestLostWithConnection)
}

// connectionLost is the error a request the loss of client's connection cut off answers. It is
// ErrRequestLostWithConnection (errors.Is) and nothing else, and names the client whose reconnect
// the retry waits for (Reconnected). unsent says the request sent nothing: the connection's life
// had ended before its send (RequestUnsent). cause is nats.go's own answer for the request, where
// it gave one (a close's nats.ErrConnectionClosed, a ForceReconnect's nats.ErrDisconnected), kept
// for the error's text alone, so a log line still says what nats.go answered while no comparison
// matches it: a running client's close is a loss, which a caller retries, and not the lasting
// nats.ErrConnectionClosed of a stopped client (lostOrClosed). handle is the connection of the
// bucket handle whose call the loss ended, and hookRunEnded the channel the end of the client's
// next run of its reconnect hooks closes, taken when the loss was made (onHandle); both are nil
// for any other request.
type connectionLost struct {
	client       *Client
	unsent       bool
	cause        error
	handle       *nats.Conn
	hookRunEnded <-chan struct{}
}

func (e *connectionLost) Error() string {
	if e.cause != nil {
		return ErrRequestLostWithConnection.Error() + ": " + e.cause.Error()
	}
	return ErrRequestLostWithConnection.Error()
}

func (e *connectionLost) Is(target error) bool { return target == ErrRequestLostWithConnection }

// Reconnected reports whether err is a request the loss of its client's connection cut off
// (connectionLost) and that client is connected again within ctx, so the caller sends the request
// again: it waits for the connection as a publish does (ensureConnWithContext), and dials a
// replacement for a connection nats.go has closed, until one is connected, ctx ends or the client
// stops. It reports true only once the client's connection is connected, so a caller that retries
// on it sends nothing before the reconnect, and false for each other end of that wait. Any other
// err, and a ctx that has ended, report false at once: the caller answers err as it always did.
// The caller releases what it holds before it calls this, since the wait lasts as long as the
// outage.
//
// A loss of a call on a bucket handle (onHandle) is retried through the handle the caller's store
// holds, which stays on the connection it was opened on until one of the client's reconnect hooks
// moves it (a store's Rewatch), and the hooks run only once the client is connected again: a call
// on a handle of a connection the client has replaced answers the loss again at once (watchedOn).
// So for such a loss it waits for the hooks too (awaitHandleMoved) before it reports true.
func Reconnected(ctx context.Context, err error) bool {
	var lost *connectionLost
	if !errors.As(err, &lost) || lost.client == nil || ctx.Err() != nil {
		return false
	}
	if lost.client.ensureConnWithContext(ctx) != nil {
		return false
	}
	return lost.handle == nil || lost.client.awaitHandleMoved(ctx, lost)
}

// awaitHandleMoved is Reconnected's wait, once c is connected again, for lost, the loss of a call
// on a bucket handle. It reports true at once when c still serves on the handle's connection, as
// after a drop and a reconnect in place, which every handle outlives, or when its reconnect hooks
// have covered every connection event (rewatch); otherwise once a run of the hooks has ended since
// the loss was made (lost.hookRunEnded, endHookRun), whatever the run answered. The hooks stop at
// the first that fails, and one before it may have moved the caller's store - cmd/listener's
// moves every cache it can - so a caller whose store moved is not held until a run succeeds. One
// whose store did not move answers the loss again and waits for the next run, which the client's
// recovery makes after a failed one: one call per run, never a loop on the old handle. It reports
// false when ctx ends or c stops first, and at once under a run of the hooks (inHookRun), whose own
// end is the one it would wait for.
func (c *Client) awaitHandleMoved(ctx context.Context, lost *connectionLost) bool {
	c.mu.Lock()
	moved := c.Conn == lost.handle || c.connEvents == c.hookedEvents
	c.mu.Unlock()
	if moved {
		return true
	}
	if inHookRun(ctx) {
		return false
	}
	select {
	case <-lost.hookRunEnded:
		return true
	case <-ctx.Done():
		return false
	case <-c.stopCh:
		return false
	}
}

// onHandle is err, the answer of a call on a bucket handle opened on conn (watchedOn, BoundedOn),
// with the loss in it, if any names a client, marked as that handle's: the loss names conn and the
// channel the end of the client's next run of its reconnect hooks closes, taken now, so
// Reconnected waits for a run that ends after this loss and not for one that ended before it. The
// loss is marked where it lies in err, since a place inside the call may have named it already (a
// legacy KV handle's JetStream request, namedRequests): each loss is made for the one request it
// ends and reaches its caller only through this call's answer. One marked already, an inner
// call's, keeps the run it took.
func onHandle(err error, conn *nats.Conn) error {
	var lost *connectionLost
	if !errors.As(err, &lost) || lost.client == nil || lost.handle != nil {
		return err
	}
	lost.client.mu.Lock()
	lost.handle, lost.hookRunEnded = conn, lost.client.hookRunEndedLocked()
	lost.client.mu.Unlock()
	return err
}

// hookRunEndedLocked returns the channel the end of c's next run of its reconnect hooks closes
// (endHookRun), making it when none is taken, for a caller that holds c.mu.
func (c *Client) hookRunEndedLocked() chan struct{} {
	if c.hookRunEnded == nil {
		c.hookRunEnded = make(chan struct{})
	}
	return c.hookRunEnded
}

// endHookRun closes the channel hookRunEndedLocked handed out, if one was taken, at the end of a
// run of c's reconnect hooks (rewatch), whatever the run answered, so each wait for a handle's
// move begun before it ends (awaitHandleMoved). The next channel is made when one is next taken.
func (c *Client) endHookRun() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hookRunEnded != nil {
		close(c.hookRunEnded)
		c.hookRunEnded = nil
	}
}

// hookRunKey marks the context of a run of the reconnect hooks (whileConnected).
type hookRunKey struct{}

// inHookRun reports whether ctx is the context of a run of the reconnect hooks, or one made from
// it: a hook's own wait for a handle to move would wait for the end of the run it is part of.
func inHookRun(ctx context.Context) bool {
	run, _ := ctx.Value(hookRunKey{}).(bool)
	return run
}

// RequestUnsent reports whether err is a request lost with its connection that sent nothing, its
// connection down at the call or its life ended before the send (connectionLost.unsent), so the
// server cannot hold what it asked. A caller that waited for the connection with its lock let go
// makes such a request again at once rather than as a retried failure. A request whose send began
// is never one, though the loss may have come before its bytes left.
func RequestUnsent(err error) bool {
	var lost *connectionLost
	return errors.As(err, &lost) && lost.unsent
}

// connForRequest is the wait a request on c makes for its connection before it is sent:
// ensureConnWithContext's, which waits within ctx for a connection nats.go is reconnecting
// and dials a replacement for one nats.go has closed, except for a request
// whose caller holds something across it (lockHeld): every request on a client every
// caller of which holds something across its requests
// (withLossAtOnce), the session consumers' client, whose callers hold a session's lock, the shared
// stream read or a relay's restart turn; and a request made under a context its caller marks
// as made under a lock of its own (WithLockHeld), a session's lock or a role's keep guard,
// on any client.
// There a request made while the connection is down, nats.go reconnecting it or having closed it,
// answers the loss at once, unsent and with no answer of nats.go's as its cause (connectionLost): a
// wait made here would be made with all of that held, for as long as the outage lasts, and the dial
// of a closed connection's replacement lasts until a server answers, up to ten attempts a second
// apart (connectWithContext). The wait is its caller's to make once it has let go of what it holds
// (Reconnected, which dials that replacement). Whether the connection is up is read within
// ConnLockWait (upWithinLockWait), with no lock of the client's held: nats.go holds its connection
// lock through a reconnect's dial and handshake, and a read that lock keeps waiting longer is a
// reconnect's, so the connection is down. A false "down" on a loaded box costs the caller one
// loss it need not have had, and holds it no longer. The send that follows an "up" answer takes
// nats.go's lock as every send does; a confirmed request's subscribe, publish and flush do so on a
// goroutine of their own, and their caller waits for them within ConnLockWait until the publish
// begins (heldSend); a publish that has begun is waited for until the connection's loss or ctx, as
// a send on the caller's own goroutine is. A client still awaiting its first connection
// (WithConnectInBackground), and a stopped one, answer as ensureConnWithContext does.
func (c *Client) connForRequest(ctx context.Context) error {
	if c.lockHeld(ctx) && !c.stopped() {
		c.mu.Lock()
		conn, awaiting := c.Conn, c.awaitingConnection
		c.mu.Unlock()
		if conn != nil && !awaiting {
			if !upWithinLockWait(ctx, conn) {
				return &connectionLost{client: c, unsent: true}
			}
			return nil
		}
	}
	return c.ensureConnWithContext(ctx)
}

// lockHeld reports whether a request on c under ctx is made by a caller that holds a lock across
// it: c answers every request's loss at once (withLossAtOnce), or ctx is marked (WithLockHeld). A
// nil c is a connection no client owns (RequestConfirmedOnConn), whose requests read the mark
// alone. Such a request makes no wait for its connection (connForRequest), and each read of
// nats.go's state on its way to its send is given ConnLockWait at most (readHeldWithin).
func (c *Client) lockHeld(ctx context.Context) bool {
	return (c != nil && c.lossAtOnce) || LockHeld(ctx)
}

// readHeldWithin is readWithin under ctx for a request whose caller holds a lock across it when
// held is set (Client.lockHeld), which gives the read ConnLockWait at most, whatever ctx's deadline:
// nats.go holds the connection lock the read waits for through a reconnect's dial and handshake, up
// to its connect timeout, and a read that lock keeps waiting longer is one the caller would make
// with its own lock held. The read reports false then while ctx still runs, and its caller answers
// the loss, unsent (unreadBeforeSend). A ctx that can never end is bounded by ConnLockWait alone. A
// request with no lock held reads within ctx, as readWithin does.
func readHeldWithin[T any](ctx context.Context, held bool, read func() T) (T, bool) {
	if !held {
		return readWithin(ctx, read)
	}
	bounded, cancel := lockWaitContext(ctx)
	defer cancel()
	return readWithin(bounded, read)
}

// lockWaitContext is ctx with the bound of ConnLockWait that a call whose caller holds a lock
// across it gives each read and send before its publish (readHeldWithin, upWithinLockWait,
// awaitConnectedFor, namedHeldOn, heldSend.wait): it ends ConnLockWait from now, or with ctx. A
// caller that wants the bound alone, whatever ctx does, hands it context.WithoutCancel(ctx).
//
// Under a context a test marks (lockWaitHold), the bound starts to run only once the mark's release
// is closed, and never while it stays open: a row's setup meets no such bound however long a loaded
// machine takes over it, and a row that proves a bound lets it run once it holds what the bound
// must end. Outside the tests that costs a call nothing but the read of ctx's value.
func lockWaitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	hold, _ := ctx.Value(lockWaitKey{}).(*lockWaitHold)
	if hold == nil {
		return context.WithTimeout(ctx, ConnLockWait)
	}
	bounded, cancel := context.WithCancel(ctx)
	go hold.run(bounded, cancel)
	return bounded, cancel
}

// lockWaitKey is the key under which a test's context carries a lockWaitHold.
type lockWaitKey struct{}

// lockWaitHold holds the bounds of ConnLockWait that calls under a test's context arm
// (lockWaitContext) until release is closed, and runs ranOut, when it is set, as each of them runs
// out. A nil release holds them for good. Nothing outside the tests makes one.
type lockWaitHold struct {
	release <-chan struct{}
	ranOut  func()
}

// run ends bounded (cancel) ConnLockWait after h's release, unless bounded ends first.
func (h *lockWaitHold) run(bounded context.Context, cancel context.CancelFunc) {
	select {
	case <-h.release:
	case <-bounded.Done():
		return
	}
	timer := time.NewTimer(ConnLockWait)
	defer timer.Stop()
	select {
	case <-timer.C:
		cancel()
		if h.ranOut != nil {
			h.ranOut()
		}
	case <-bounded.Done():
	}
}

// lockHeldKey is the key WithLockHeld marks a context with.
type lockHeldKey struct{}

// WithLockHeld returns ctx marked as the context of calls its caller makes while it holds a lock of
// its own across them: a session's lock (cmd/listener's sessionLocks), a role's keep guard
// (roleKeepGuards). A call made under it while its connection is down sends nothing and answers the
// loss at once, unsent, rather than wait for the connection with that lock held: a request's wait
// for its connection (connForRequest), a stored forward's (StartRequestStoredWithin), a request's
// on a connection no client owns (RequestConfirmedOnConn), BoundedOn's, BoundedOnConnection's and
// Bounded's (awaitConnectedFor), and the resend a stored publish makes once its connection is back
// (sendStored), which it leaves to its caller. Nor does such a call wait out a reconnect's
// handshake, which holds nats.go's connection lock, on its way to its send: each read of the
// connection's state there is given ConnLockWait (readHeldWithin), and a confirmed request's
// subscribe, state reads and publish are waited for within ConnLockWait, on a goroutine of their
// own, until the publish begins (heldSend). A read, or a send whose publish has not begun, that
// has not answered by then answers the loss too, unsent, since nothing was published; a publish
// that has begun is waited for until the connection's loss or ctx, and answers the loss with its
// send not known. Its reply inbox ends off the caller's goroutine, whatever answered the
// request (endReplies). The caller lets its lock go, waits for the connection (Reconnected)
// and takes the lock again before it makes the call again.
// Every request on the session consumers' client answers so, marked or not,
// since every caller of that client holds such a lock (withLossAtOnce). The mark is a value of ctx,
// so a context made from ctx carries it, context.WithoutCancel's among them.
func WithLockHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, lockHeldKey{}, true)
}

// LockHeld reports whether ctx is marked by WithLockHeld. A caller outside the bus that sends again
// in place after a loss reads it to answer the loss itself instead under a lock, as the bus's own
// calls do.
func LockHeld(ctx context.Context) bool {
	held, _ := ctx.Value(lockHeldKey{}).(bool)
	return held
}

// lostIfClosed is err, nats.go's answer for a call the bus made directly on conn, a connection of
// the client's, rather than through a request that watches it: the loss of that connection
// (connectionLost, unsent when nats.go refused the call before writing anything, and with err as
// its cause) when err is nats.go's answer for a close (closeAnswer) on a running client, and err
// as it is otherwise. Three such calls read it: the dial of a closed connection's replacement that
// found no server (ensureConnWithContext), a core publish whose publish or flush nats.go answered
// for a close (PublishCoreContext), and a bucket handle's call on the connection it was built on,
// once the client has replaced that connection (watchedOn). A running client's close is a loss its
// caller retries once the connection is back (Reconnected), as a request answers it (lostOrClosed).
// A stopped client's close stays nats.go's error, which its caller reads as lasting, and so does a
// call made with no connection to lose (a nil conn), and any call on a nil c, a connection no
// client owns.
func (c *Client) lostIfClosed(err error, conn *nats.Conn, unsent bool) error {
	if c == nil || conn == nil || !closeAnswer(err) || c.stopped() {
		return err
	}
	return &connectionLost{client: c, unsent: unsent, cause: err}
}

// upWithinLockWait reports whether conn can take a send now, connected or draining, as
// ensureConnWithContext reads it, from a read of its status made within ConnLockWait
// (lockWaitContext, readWithin), whatever ctx's own end: a read that has not answered by then
// waits for the connection lock nats.go holds through a reconnect's dial and handshake, and reads
// down.
func upWithinLockWait(ctx context.Context, conn *nats.Conn) bool {
	bounded, cancel := lockWaitContext(context.WithoutCancel(ctx))
	defer cancel()
	status, answered := readWithin(bounded, conn.Status)
	return answered && (status == nats.CONNECTED || status == nats.DRAINING_SUBS || status == nats.DRAINING_PUBS)
}

// closeAnswer reports whether err is nats.go's answer for a close of its connection: the
// connection closed, draining, its drain timed out, no server left to reconnect to, or a forced
// reconnect that cut the request off, which nats.go v1.55.0 answers nats.ErrDisconnected
// (newRequest, nats.go:4962-4966).
func closeAnswer(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrConnectionDraining) ||
		errors.Is(err, nats.ErrDrainTimeout) || errors.Is(err, nats.ErrNoServers) ||
		errors.Is(err, nats.ErrDisconnected)
}

// closedUnder reports whether err, a request's answer, is nats.go's answer for a close of the
// watched connection (closeAnswer) given once that connection was lost: its life has ended, or it
// is not connected, or it has reconnected since the watch began. nats.go answers a request a close
// cut off before it reports the close (close clears the pending requests and wakes each sync
// subscription, nats.go v1.55.0 :6265, before changeConnStatus, :6321), and a ForceReconnect
// answers each pending request nats.ErrDisconnected before it reports the connection reconnecting
// (:2664-2678), so the answer can come before the life's end. The same answer while the connection
// is still connected and has not reconnected since the watch began is a handle's of an earlier
// connection the client has since replaced, which no retry on the client's connection answers, so
// it stays nats.go's: its caller reads it as lasting. A watch that follows no connection names
// nothing.
//
// The read of the connection's state waits for nats.go's connection lock, which nats.go holds
// through a reconnect's dial and handshake, so it runs on a goroutine of its own beside the life
// and is waited for at most ConnLockWait: a lock held longer is a reconnect's, and the answer is
// lost.
//
// A close of a socket of the connection since the watch began (epoch) or the connection's close
// for good (quit) is the connection lost with no read at all. A watch that began with the
// connection down (downStart) has no life, events or count to read: its connection is lost when its
// epoch moved, it closed for good, or a read of whether it is closed answers closed or does not
// answer within ConnLockWait; a close answer with none of these is a stale handle's, of a
// connection the client has since replaced, and stays nats.go's.
func (w connWatch) closedUnder(err error) bool {
	if w.conn == nil || !closeAnswer(err) {
		return false
	}
	if !lifeCurrent(w.life) || closedNow(w.epoch) || closedNow(w.quit) {
		return true
	}
	conn, reconnects, downStart := w.conn, w.reconnects, w.downStart
	up := make(chan bool, 1)
	go func() {
		if downStart {
			up <- !conn.IsClosed()
			return
		}
		up <- conn.IsConnected() && conn.Stats().Reconnects == reconnects
	}()
	budget := time.NewTimer(ConnLockWait)
	defer budget.Stop()
	select {
	case connected := <-up:
		return !connected
	case <-w.life:
		return true
	case <-w.epoch:
		return true
	case <-w.quit:
		return true
	case <-budget.C:
		return true
	}
}

// lossOf is err, the answer of a request made under ctx and waited for under bounded (bound's
// context), named, and whether it named it: the loss when the watch ended the request
// (lostWithConnection) or when err is nats.go's answer for the watched connection's close
// (closedUnder), on a running client the connectionLost of the request, sent, with nats.go's
// answer as its cause (lostOrClosed). An err that is a loss already, an inner call's, is returned
// as it is, so its fields are the call's that went out; so is any other err, and every answer once
// ctx has ended. A lasting answer (lasting) is returned as it is too, before the watch's end is
// read: a server's authorization or permission refusal already in hand is the answer, whatever
// ended the wait beside it.
func (w connWatch) lossOf(ctx, bounded context.Context, err error) (error, bool) {
	var lost *connectionLost
	if err == nil || ctx.Err() != nil || errors.As(err, &lost) || lasting(err) {
		return err, false
	}
	if lostWithConnection(bounded) {
		return w.client.lostOrClosed(nil, false), true
	}
	if w.closedUnder(err) {
		return w.client.lostOrClosed(err, false), true
	}
	return err, false
}

// downStartWatch is the watch of a request made on a connection a read just found down, nats.go
// connecting or reconnecting it (RequestOnConnectionWithoutWait): the connection's loss epoch
// loaded after that read, its close for good and the client's stop, with no life, events or count,
// each of which a drop from before the read would end. The read waited for nats.go's lock, which
// nats.go holds across its close of the dropped socket and its RECONNECTING report, so every close
// of that drop has moved the epoch before this load. No failed reconnect attempt closes a socket,
// so until a reconnect succeeds and that connection drops, or the connection closes for good,
// nothing ends the request, and nats.go's refusal of it is its answer. A request nats.go sends
// after a reconnect is on a socket whose close moves this epoch, so the next drop ends it.
func (c *Client) downStartWatch(read connWatch) connWatch {
	watch := connWatch{client: c, conn: read.conn, quit: read.quit, stop: c.connClosing, downStart: true}
	watch.epoch, _ = captureOf(read.conn)
	return watch
}

// lasting reports whether err is an answer no reconnect changes: the server's refusal of the
// caller's publish (ErrPublishDenied) or of a consumer its grant does not name
// (ErrConsumerNotGranted), a permission violation, or an authorization error of the connection's
// credential. Such an answer, once the request has it, is never renamed the loss (lossOf).
func lasting(err error) bool {
	return errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrConsumerNotGranted) ||
		errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, nats.ErrAuthorization) ||
		errors.Is(err, nats.ErrAuthExpired) || errors.Is(err, nats.ErrAuthRevoked) ||
		errors.Is(err, nats.ErrAccountAuthExpired)
}

// lostOrClosed is the error of a request the loss of c's connection cut off, cause being nats.go's
// own answer for it, if any: the connectionLost a running client's caller retries (Reconnected),
// and on a client that was stopped (Close, Drain) nats.ErrConnectionClosed, cause itself when it is
// that error, since such a client's connection is gone for good and every caller reads that error
// as lasting. A nil c is a connection no client owns (RequestConfirmedOnConn): nothing stops it
// but its own close, which is a loss as a drop is, and its connectionLost names no client, so
// Reconnected reports false for it and its caller answers the loss as it is.
func (c *Client) lostOrClosed(cause error, unsent bool) error {
	if c == nil || !c.stopped() {
		return &connectionLost{client: c, unsent: unsent, cause: cause}
	}
	if errors.Is(cause, nats.ErrConnectionClosed) {
		return cause
	}
	return fmt.Errorf("%w: %w", errStopped, nats.ErrConnectionClosed)
}

// closedIfStopped is err, the answer of a wait for a connection, as nats.ErrConnectionClosed too
// when the client was stopped (errStopped): a request made on a stopped client answers nats.go's
// close error, which its caller reads as lasting.
func closedIfStopped(err error) error {
	if errors.Is(err, errStopped) && !errors.Is(err, nats.ErrConnectionClosed) {
		return fmt.Errorf("%w: %w", err, nats.ErrConnectionClosed)
	}
	return err
}

// sentNothingWhileDown reports whether err, a request's answer while ctx runs, is a send nats.go
// refused because the request's connection was down as the request was about to go out: nats.go
// refuses every send while it reconnects a connection (nats.ErrReconnectBufExceeded, the client
// keeping no reconnect buffer, and nats.ErrConnectionReconnecting), and a request whose
// connection's life ended before its send, on a connection nats.go has not closed, answers the same
// (unsentAtLoss). The server holds nothing of such a request, so requestConfirmed, RequestCore and
// RequestOnConnection answer it as a request made while the connection is down: they wait for the
// connection within ctx and send it once it is back.
func sentNothingWhileDown(ctx context.Context, err error) bool {
	return ctx.Err() == nil && (errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting))
}

// unsentAtLoss is the answer of a request to subject whose connection's life ended after the
// request's wait for the connection and before its send, so the request sends nothing: on a
// connection nats.go has closed, the loss, unsent, on a running client,
// and nats.ErrConnectionClosed on a stopped one (lostOrClosed), as a close
// of a running client's connection and the client's own stop answer a request;
// on a connection that is down, nats.go's refusal of a send while it
// reconnects (sentNothingWhileDown), which its caller answers by waiting for the connection. The
// read of whether conn is closed waits for nats.go's connection lock, so it is made within ctx,
// and within ConnLockWait for a request whose caller holds a lock across it (readHeldWithin); a
// read that has not answered is one made during a reconnect's handshake: the connection is down,
// and such a request's wait for it answers the loss at once (connForRequest).
func (c *Client) unsentAtLoss(ctx context.Context, conn *nats.Conn, subject string) error {
	if closed, read := readHeldWithin(ctx, c.lockHeld(ctx), conn.IsClosed); read && closed {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, true))
	}
	return Reconnecting(nats.ErrConnectionReconnecting)
}

// refusedAtSend is err, the error of a request's subscribe of its reply inbox, which nats.go gave
// before anything of the request was sent, as unsentAtLoss names it: a refusal for the close of the
// connection (closeAnswer) is the loss, unsent, on a running client and nats.ErrConnectionClosed on
// a stopped one. Any other err is returned as it is.
func (c *Client) refusedAtSend(subject string, err error) error {
	if closeAnswer(err) {
		return fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(err, true))
	}
	return err
}
