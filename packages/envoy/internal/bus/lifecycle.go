package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
)

// errStopped is what a client refuses once Drain or Close stopped it: dialling or installing a
// connection, or re-subscribing.
var errStopped = errors.New("bus: client is stopped")

// stop stops the client: recovery ends, and nothing dials, installs a connection or re-subscribes.
func (c *Client) stop() {
	c.closeOnce.Do(func() { close(c.stopCh) })
}

func (c *Client) stopped() bool {
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}

// Close stops any recovery goroutine and the keeper, and closes the underlying NATS connection,
// and takes the client out of the registry of live clients (forgetClient), since its connection
// is going. It releases a tail before closing its connection and returns once the keeper has ended
// (awaitKeeper).
func (c *Client) Close() {
	forgetClient(c)
	c.subscriptionsMu.Lock()
	var tail, active *nats.Subscription
	releasingTail := false
	if c.stopMode == clientRunning {
		c.stopMode = clientClosed
		core := &c.subscriptions[coreSubscription]
		if core.tail {
			tail, active = core.subscribed, core.active
			releasingTail = true
			c.tailReleases.Add(1)
			if core.binding == nil {
				*core = recoverableSubscription{transport: coreSubscription}
			}
		}
	}
	c.subscriptionsMu.Unlock()
	c.stop()
	if releasingTail {
		if tail != nil {
			_ = tail.Unsubscribe()
		}
		if active != nil && active != tail {
			_ = active.Unsubscribe()
		}
		c.tailReleases.Done()
	}
	c.tailReleases.Wait()
	c.mu.Lock()
	if c.Conn != nil {
		// The close reports itself (noteConnection), but only once nats.go has run its callback:
		// a read right after this call answers that the client has no connection either way.
		c.noteConnection(c.Conn, false)
		c.Conn.Close()
	}
	c.mu.Unlock()
	c.awaitKeeper()
}

// Drain stops the client and drains it, letting the deliveries already in their handlers finish,
// and returns once the connection has closed, at the latest once timeout passes on the client's
// clock (WithClock), so a blocked drain cannot keep a process alive. Its deadline is read off that
// clock, and the timers that end the deliveries' share of it and the drain itself run on it. It
// stops the client first, so neither the drain's close nor a recovery already under way reconnects
// or re-subscribes a process that is shutting down. It then
// drains the delivery subscriptions while the connection still accepts new ones: a handler
// finishing its delivery may subscribe (a forward's reply inbox, StartRequestStoredWithin), which a
// draining connection refuses. Next it runs the drain hooks (AddDrainHook), which end the KV
// watchers with requests of their own while the connection still carries them, even when the
// deliveries ran out their share of the timeout (drainHookReserve) or failed to drain. Only then
// does it drain the connection, whose Drain only starts the drain, and waits for it to close
// itself. A connection that is reconnecting is closed at once, once the hooks have run on a
// context that has already ended: nothing it sends reaches the server, so no subscription would
// drain and a reconnect would re-send them, but each hook still ends what it holds and says what
// it left to the server. A bind in flight at the stop is not waited for: one that ends while the
// subscriptions drain installs its own, which the next pass drains, and one that ends after the
// last pass drains its own, which the connection's drain takes (endBind). The close ends one
// still in flight. A reconnect nats.go reports once the client has stopped closes the connection
// only when it came after the stop (closeStopped). The stop ends the keeper too, which Drain
// waits for once the connection is closed (awaitKeeper). The stop also takes the client out of
// the registry of live clients (forgetClient), as Close does, since the connection it owns is
// going.
func (c *Client) Drain(timeout time.Duration) error {
	clk := c.ownClock()
	deadline := clk.Now().Add(timeout)
	deliveriesDeadline := deadline.Add(-min(drainHookReserve, timeout*3/10))
	c.subscriptionsMu.Lock()
	if c.stopMode == clientRunning {
		c.stopMode = clientDraining
	}
	c.subscriptionsMu.Unlock()
	forgetClient(c)
	// The stop and the reconnect count are one step under mu, so a reconnect callback that finds
	// the client stopped also finds the count (closeStopped).
	c.mu.Lock()
	c.stop()
	conn := c.Conn
	// A draining connection is no connection to serve with
	// (nats.Conn.Status reads DRAINING_SUBS, never CONNECTED).
	c.noteConnection(conn, false)
	c.drainedReconnects = conn.Stats().Reconnects
	c.mu.Unlock()
	defer c.awaitKeeper()
	defer conn.Close()
	if conn.IsReconnecting() {
		// Nothing sent while reconnecting reaches the server, so no subscription would drain and
		// a reconnect would re-send them: the connection is closed at once. The drain hooks still
		// run first, on a context that has already ended (runDrainHooks reads the connection as
		// lost), so each ends what it holds and says what it left to the server; a drain that ran
		// none ended no KV watcher and said nothing of any.
		c.runDrainHooks(conn, deadline)
		return fmt.Errorf("drain NATS: %w", nats.ErrConnectionReconnecting)
	}
	if err := c.drainDeliveries(deliveriesDeadline); err != nil {
		// The deliveries did not drain in their share. The hooks still end the KV watchers within
		// what is left, so the close does not leave their consumers for the server to time out.
		c.runDrainHooks(conn, deadline)
		return err
	}
	// The drain hooks end what the connection's drain cannot end cleanly, such as the KV watchers'
	// ordered consumers, whose delete would race the connection's drain (AddDrainHook), and they
	// run while the connection still carries their requests.
	c.runDrainHooks(conn, deadline)
	// nats.go's Drain only starts the drain, and the CLOSED event decides when it ends. nats.go
	// v1.55.0 keeps Close terminal when it races Drain, so this event does not rely on a transient
	// DRAINING_PUBS state. The wait stays necessary because Drain returns before the connection
	// closes.
	closed := conn.StatusChanged(nats.CLOSED)
	defer conn.RemoveStatusListener(closed)
	if err := conn.Drain(); err != nil {
		return err
	}
	expired := clk.NewTimer(deadline.Sub(clk.Now()))
	defer expired.Stop()
	select {
	case <-closed:
		return nil
	case <-expired.C():
		return fmt.Errorf("drain NATS: %w", context.DeadlineExceeded)
	}
}

// drainHookReserve is the part of Drain's timeout kept from the delivery subscriptions for the
// drain hooks and the connection's own drain, so a delivery still in its handler near the deadline
// cannot leave the hooks no time and make each KV watcher's consumer delete fail at ERROR. A
// delivery's handler can take seconds (a role-lane forward waits up to 2 s for the stream's
// acknowledgement, a session delivery up to its request limit), while a hook's delete is one
// round trip per watcher, run for every watcher at once, and the connection's drain a flush and
// a close: 3 s is comfortably more than one round trip even over a relay. The listener drains for
// 13 s, so its deliveries keep the 10 s they had before the hooks and the hooks get their 3 s on
// top. A drain shorter than 10 s keeps 30% of its timeout instead, so its deliveries still get
// most of it.
const drainHookReserve = 3 * time.Second

// drainPace is how often drainDeliveries reads again whether a subscription it drains is still
// valid. It only re-reads that state, on the wall clock, and decides nothing: the deliveries' share
// ends on a timer of the client's clock.
const drainPace = 10 * time.Millisecond

// drainDeliveries drains the delivery subscriptions, pass after pass while a bind in flight
// installs one more, and waits until each is no longer valid, at the latest until deadline, a
// moment on the client's clock (WithClock), whose timer ends the wait there.
func (c *Client) drainDeliveries(deadline time.Time) error {
	clk := c.ownClock()
	shareEnded := clk.NewTimer(deadline.Sub(clk.Now()))
	defer shareEnded.Stop()
	pace := time.NewTicker(drainPace)
	defer pace.Stop()
	waitUntil := func(done func() bool) error {
		for !done() {
			select {
			case <-shareEnded.C():
				return fmt.Errorf("drain NATS: %w", context.DeadlineExceeded)
			case <-pace.C:
			}
		}
		return nil
	}
	for {
		delivering := c.deliveringSubscriptions()
		if len(delivering) == 0 {
			return nil
		}
		for _, subscription := range delivering {
			if err := subscription.Drain(); err != nil {
				return err
			}
		}
		for _, subscription := range delivering {
			if err := waitUntil(func() bool { return !subscription.IsValid() }); err != nil {
				return err
			}
		}
	}
}

// deliveringSubscriptions returns the installed subscriptions that are still valid, those a pass
// of Drain has yet to drain. Finding none during a Drain, it records that Drain has taken its last
// (clientDrainCollected).
func (c *Client) deliveringSubscriptions() []*nats.Subscription {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	var delivering []*nats.Subscription
	for _, subscription := range c.subscriptions {
		if subscription.active != nil && subscription.active.IsValid() {
			delivering = append(delivering, subscription.active)
		}
	}
	if len(delivering) == 0 && c.stopMode == clientDraining {
		c.stopMode = clientDrainCollected
	}
	return delivering
}

func (c *Client) ensureConn() error {
	return c.ensureConnWithContext(context.Background())
}

// reconnectRecheck is how long ensureConnWithContext's wait for a reconnect goes without reading
// the connection's own status again. nats.go runs a connection's callbacks one after another on
// one goroutine, so the reconnect's event (ConnectionChanged) can wait behind a slow callback
// queued before it while the connection is already connected; the re-read finds it then. It runs
// on the clock of the client that owns the connection (WithClock), and on the wall clock for a
// connection no client owns (awaitConnected).
const reconnectRecheck = time.Second

// ensureConnWithContext returns once the client has a usable connection. A connection nats.go is
// reconnecting is waited for, until it reconnects, ctx ends or the client stops, and read again at
// each connection event (ConnectionChanged) and at least every reconnectRecheck, rather than
// polled: with the reconnect buffer off, a publish while reconnecting would otherwise fail at once,
// and a webhook that fails answers 503 to a sender that does not redeliver. A wait whose ctx ends
// first returns ErrReconnecting with ctx's error (reconnectWaitEnded), so the caller's answer says
// the bus is reconnecting, and the caller sends nothing. A closed connection is replaced by
// dialling a new one, unless the client is stopped. Callers that find the same connection closed
// at once (the recovery its ClosedCB starts, and a publish) each dial one, and only the first to
// finish replaces it: the others close theirs and serve with that one. So every connection the
// client dials is either c.Conn, which Close and Drain close, or closed already; one
// left open beside it would outlive Close, and, with MaxReconnect -1, reconnect forever once its
// server is gone. A client that connects in the background (WithConnectInBackground) holds, from
// its constructor on, a connection nats.go has yet to connect for the first time and does not
// close before then, so a caller waits for that first connection as for a reconnect, and nothing
// here dials beside nats.go before it; a connection dialled later to replace a closed one is an
// ordinary one, connected before it is installed.
//
// Each read of the connection's status waits for nats.go's connection lock, which nats.go holds
// through a reconnect's dial and handshake, up to the attempt's connect timeout (connectTimeout,
// 5 s). So each read is made within ctx (readWithin). A wait made during a handshake ends at ctx's
// end too, with the same ErrReconnecting, and not when the attempt ends. A ctx that can never end
// (ensureConn) reads at once on the caller's goroutine, and waits for the lock as long as nats.go
// holds it.
func (c *Client) ensureConnWithContext(ctx context.Context) error {
	for {
		c.mu.Lock()
		conn := c.Conn
		// The channel is taken with the connection, before its state is read, so an event that
		// lands between the read and the wait below closes the channel the wait is on.
		changed := c.connChangedLocked()
		c.mu.Unlock()
		// One read of conn's status, made within ctx (readWithin): the read waits for nats.go's
		// connection lock, which nats.go holds through a reconnect's dial and handshake. A read that
		// has not answered when ctx ends is a wait for a connection nats.go is reconnecting, and it
		// ends as one (reconnectWaitEnded).
		var status nats.Status
		if conn != nil {
			var answered bool
			if status, answered = readWithin(ctx, conn.Status); !answered {
				return reconnectWaitEnded(ctx)
			}
		}
		// A live connection serves even a stopped client: deliveries still in their handlers during
		// Drain publish their forwards and exceptions through it.
		if conn != nil && (status == nats.CONNECTED || status == nats.DRAINING_SUBS || status == nats.DRAINING_PUBS) {
			return nil
		}
		if c.stopped() {
			return errStopped
		}
		if conn != nil && status != nats.CLOSED {
			c.reconnectWaits.Add(1)
			if c.reconnectWaitTick != nil {
				c.reconnectWaitTick()
				select {
				case <-changed:
					continue
				default:
				}
			}
			recheck := c.ownClock().NewTimer(reconnectRecheck)
			select {
			case <-ctx.Done():
				recheck.Stop()
				return reconnectWaitEnded(ctx)
			case <-c.stopCh:
				recheck.Stop()
				return errStopped
			case <-changed:
			case <-recheck.C():
			}
			recheck.Stop()
			continue
		}

		nc, err := connectWithContext(ctx, newCallbackLines(c.log(), c.name), c.name, c.urls, c.connectionSettings, c.dialer, c.ownDialClock(), c.callbacks(), c.reconnectErrClock)
		if err != nil {
			return err
		}
		js, handle, err := c.jetStreamOn(nc)
		if err != nil {
			nc.Close()
			return err
		}
		maxPayload, _ := readWithin(ctx, nc.MaxPayload)

		c.mu.Lock()
		// Drain and Close read c.Conn under c.mu after stopping the client, so checking here, under
		// the same lock, means a connection dialled while they ran is either theirs to close or
		// never installed.
		if c.stopped() {
			c.mu.Unlock()
			nc.Close()
			return errStopped
		}
		if c.Conn != conn {
			// Another caller replaced the closed connection first. Its replacement is the one to
			// serve with, so this one closes without its callbacks: its ClosedCB would start a
			// recovery of a client that has a connection, and its DisconnectedErrCB would log
			// "envoy nats disconnected" under the client's name, as if the connection it serves with
			// had dropped. The line below says what happened instead.
			c.mu.Unlock()
			nc.SetClosedHandler(nil)
			nc.SetDisconnectErrHandler(nil)
			nc.Close()
			c.log().Info("envoy nats discarded a second replacement connection", slog.String("name", c.name))
			continue
		}
		c.Conn = nc
		c.noteSeverable(nc)
		c.js, c.jetStream = c.readsOwnRefusals(nc, js), handle
		// connectWithContext returns only a connection that connected.
		c.markConnected(nc, true, maxPayload)
		c.markHooksDueLocked()
		c.connectionChangedLocked()
		c.mu.Unlock()
		c.afterInstallForTest(nc)
		return nil
	}
}
