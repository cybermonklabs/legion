package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

func (c *Client) callbacks() connectCallbacks {
	return connectCallbacks{
		reconnected:  c.queueReconnect,
		disconnected: c.onDisconnect,
		closed:       c.onClosed,
		asyncErr:     c.onAsyncError,
		state:        c.noteConnection,
	}
}

// hooks took - 12 s of a failing hook's requests, where cmd/listener's delivery lease releases
// the machine's record after 3 s of its receive signal reading down. The flag is still moved on
// that goroutine alone (noteConnection), so a set and the clear of a later disconnect keep
// nats.go's own order, and this callback returns before the event's work begins.
func (c *Client) queueReconnect(nc *nats.Conn) {
	c.connectionChanged()
	c.countConnectionEvent(nc)
	c.reconnectQueueMu.Lock()
	c.reconnectQueue = append(c.reconnectQueue, nc)
	running := c.reconnectRunning
	c.reconnectRunning = true
	c.reconnectQueueMu.Unlock()
	if running {
		return
	}
	c.runEventWork(c.workThroughReconnects)
}

func (c *Client) countConnectionEvent(nc *nats.Conn) {
	if c.stopped() {
		return
	}
	reconnects := reconnectsOf(nc)
	c.mu.Lock()
	defer c.mu.Unlock()
	if nc != c.Conn || c.stopped() {
		return
	}
	c.markHooksDueLocked()
	c.clearPublishDenials()
	c.subscriptionsMu.Lock()
	core := &c.subscriptions[coreSubscription]
	core.refused = false
	core.sentOn, core.sentReconnects = nc, reconnects
	c.subscriptionsMu.Unlock()
}

func (c *Client) workThroughReconnects() {
	for {
		c.reconnectQueueMu.Lock()
		if len(c.reconnectQueue) == 0 {
			c.reconnectRunning = false
			c.reconnectQueueMu.Unlock()
			return
		}
		nc := c.reconnectQueue[0]
		c.reconnectQueue[0] = nil
		c.reconnectQueue = c.reconnectQueue[1:]
		c.reconnectQueueMu.Unlock()
		c.onReconnect(nc)
	}
}

func (c *Client) onClosed(nc *nats.Conn, written <-chan struct{}) {
	if c.closedHook != nil {
		c.closedHook()
	}
	c.connectionChanged()
	c.runEventWork(c.recover)
	c.closeHandled(nc, written)
}

func (c *Client) onConnect(nc *nats.Conn) {
	c.mu.Lock()
	if nc == c.Conn {
		c.awaitingConnection = false
	}
	c.mu.Unlock()
	c.queueReconnect(nc)
}

func (c *Client) onReconnect(nc *nats.Conn) {
	if c.stopped() {
		c.closeStopped(nc)
		return
	}
	pending, restoreErr := c.restoreSubscriptions()
	if errors.Is(restoreErr, errStopped) {
		c.closeStopped(nc)
		return
	}
	if restoreErr != nil {
		c.log().Error("envoy nats resubscribe failed", slog.String("name", c.name), slog.String("error", restoreErr.Error()))
	}
	if c.stopped() {
		return
	}
	hookErr := c.rewatch()
	if hookErr != nil {
		if c.stopped() {
			c.log().Info("envoy nats reconnect hooks cancelled", slog.String("name", c.name), slog.String("error", hookErr.Error()))
			return
		}
		if errors.Is(hookErr, errRunSuperseded) {
			c.reportSuperseded(hookErr)
			hookErr = nil
		} else {
			c.reportHookFailure(hookErr)
		}
	}
	if pending || restoreErr != nil || hookErr != nil {
		c.runEventWork(c.recover)
	}
}

func (c *Client) closeStopped(nc *nats.Conn) {
	c.mu.Lock()
	current, drained := nc == c.Conn, c.drainedReconnects
	c.mu.Unlock()
	if !current || nc.Stats().Reconnects != drained {
		markClosing(nc)
		nc.Close()
	}
}

// AddReconnectHook registers recovery for state that is attached to NATS but not represented by
// Client subscriptions, such as KV watchers. After each connection event, a reconnect in place or a
// connection the client dials to replace a closed one, a run of the hooks on the client's connection
// begins that covers it, whatever restoring the subscriptions returned. A run covers every event
// counted before it began, so an event that lands between runs gets a run of its own and a burst of
// events that land before one begins gets one. Runs take turns, never two at once, and a run that
// fails is run again by a recovery, the only way an event gets a second run. No run is on nats.go's
// callback goroutine (onReconnect, recover), so a hook may ask the server and wait for its answer;
// a disconnect's hooks may run while it waits, and a hook that then fails leaves the hooks due.
//
// A hook is given the run's context (whileConnected), which ends when conn leaves CONNECTED or the
// client stops, and waits on nothing past it: it makes each request it can under it, and waits for
// one nats.go gives no context (the legacy bucket lookup, a previous watcher's consumer delete)
// only until it ends. A request sent on a connection that then drops gets no answer, and one that
// waited out its own bound (10 s for most) there would keep the next reconnect's run behind this
// one (TestASecondReconnectRunsItsHooksWithoutWaitingOutTheFirstRunsRequest). A hook whose context
// has ended returns, with the context's error or its request's. Under that context Reconnected
// answers false for a loss of a call on a bucket handle a hook has yet to move (inHookRun), rather
// than wait for the end of the run it is part of.
func (c *Client) AddReconnectHook(hook func(ctx context.Context, conn *nats.Conn) error) {
	if hook == nil {
		return
	}
	c.reconnectHooksMu.Lock()
	c.reconnectHooks = append(c.reconnectHooks, hook)
	c.reconnectHooksMu.Unlock()
}

// AddDisconnectHook registers what state attached to NATS, such as a KV watcher's cache, does when
// the client's connection is lost. nats.go reconnects forever and keeps a watcher's subscription
// open through the outage, so the watcher never ends and nothing else says its cache has stopped
// following the bucket. The hooks run on every disconnect of the client's connection, in the order
// they were added, on nats.go's callback goroutine and so before the reconnect hooks of the
// reconnect that follows, and at once: no reconnect hook holds that goroutine (queueReconnect).
// A hook returns at once: it runs inside that callback.
func (c *Client) AddDisconnectHook(hook func()) {
	if hook == nil {
		return
	}
	c.reconnectHooksMu.Lock()
	c.disconnectHooks = append(c.disconnectHooks, hook)
	c.reconnectHooksMu.Unlock()
}

func (c *Client) onDisconnect() {
	c.connectionChanged()
	c.reconnectHooksMu.Lock()
	hooks := slices.Clone(c.disconnectHooks)
	c.reconnectHooksMu.Unlock()
	for _, hook := range hooks {
		hook()
	}
}

// AddDrainHook registers an end Drain gives to state attached to NATS that the client does not
// subscribe for itself, such as KV watchers, while the connection still carries requests. Drain
// runs every hook once, all at once, after the delivery subscriptions have drained or run out
// their share of the timeout, and waits for every one to return before the connection's own
// drain, with ctx ending at Drain's deadline, or as soon as the connection is lost, with
// ErrConnectionLost as its cause. The hooks have no order of execution, whatever the order they
// were added in: a hook that waits, such as a KV watcher's end on a read of its bucket's stream
// still in flight, holds back none of the others' requests, and a hook whose steps must come in
// an order holds both steps itself. A drain of a connection that is reconnecting runs every hook
// on a context that has already ended that way, then closes the connection at once, since nothing
// it sent would reach the server.
//
// The connection's own drain cannot end a KV watcher cleanly. nats.go deletes the ordered
// consumer it created for the watcher once it has removed the watcher's subscription
// (checkDrained), so the connection's drain, which waits only for its subscriptions, reaches its
// publishes, refuses the delete as "connection draining" or closes under it, depending on the
// scheduler. A hook that stops the watcher sends that delete itself, as a request it waits for.
func (c *Client) AddDrainHook(hook func(ctx context.Context)) {
	if hook == nil {
		return
	}
	c.reconnectHooksMu.Lock()
	c.drainHooks = append(c.drainHooks, hook)
	c.reconnectHooksMu.Unlock()
}

// ErrConnectionLost is the cause of a drain hook's context (context.Cause) when the connection
// was lost while the hooks ran. nats.go then refuses a request with the reconnect buffer off
// ("outbound buffer limit exceeded"), and a request already sent gets no answer, so what a hook
// had still to ask the server is left to the server: an ordered consumer whose interest is gone is
// deleted by its inactive threshold.
var ErrConnectionLost = errors.New("bus: the connection was lost during the drain")

func (c *Client) runDrainHooks(conn *nats.Conn, deadline time.Time) {
	c.reconnectHooksMu.Lock()
	hooks := slices.Clone(c.drainHooks)
	c.reconnectHooksMu.Unlock()
	if len(hooks) == 0 {
		return
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	lost := conn.StatusChanged(nats.DISCONNECTED, nats.RECONNECTING, nats.CLOSED)
	defer conn.RemoveStatusListener(lost)
	if !conn.IsConnected() {
		cancel(ErrConnectionLost)
	}
	ctx, cancelDeadline := c.ownClock().WithDeadline(ctx, deadline)
	defer cancelDeadline()
	ctx, cancelShown := clock.WithShownDeadline(ctx)
	defer cancelShown()
	go func() {
		select {
		case _, ok := <-lost:
			if ok {
				cancel(ErrConnectionLost)
			}
		case <-ctx.Done():
		}
	}()
	var running sync.WaitGroup
	for _, hook := range hooks {
		running.Go(func() { hook(ctx) })
	}
	running.Wait()
}

func (c *Client) rewatch() error {
	c.rewatchMu.Lock()
	defer c.rewatchMu.Unlock()
	c.mu.Lock()
	conn, events := c.Conn, c.connEvents
	due := events != c.hookedEvents
	c.mu.Unlock()
	if !due {
		return nil
	}
	defer c.endHookRun()
	if err := c.runReconnectHooks(conn); err != nil {
		if errors.Is(err, errRunSuperseded) {
			return err
		}
		c.mu.Lock()
		c.lastHookErr = err
		c.mu.Unlock()
		return err
	}
	c.mu.Lock()
	c.hookedEvents = events
	c.lastHookErr = nil
	if c.connEvents == events {
		c.hooksDueSince = time.Time{}
	} else {
		c.hooksDueSince = c.now()
	}
	c.mu.Unlock()
	return nil
}

func (c *Client) hooksDue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connEvents != c.hookedEvents
}

func (c *Client) reportHookFailure(err error) {
	stall, _ := c.HookStall()
	level, msg := slog.LevelWarn, "envoy nats reconnect hook failed; it is retried"
	if stall >= RepairGrace {
		level, msg = slog.LevelError, "envoy nats reconnect hooks have not succeeded"
	}
	c.log().Log(context.Background(), level, msg,
		slog.String("name", c.name),
		slog.String("error", err.Error()),
		slog.Int64("stall_ms", stall.Milliseconds()))
}

func (c *Client) reportSuperseded(err error) {
	if stall, _ := c.HookStall(); stall >= RepairGrace {
		c.reportHookFailure(err)
		return
	}
	c.log().Info("envoy nats reconnect hooks superseded by a newer connection event", slog.String("name", c.name), slog.String("error", err.Error()))
}

func (c *Client) runReconnectHooks(conn *nats.Conn) error {
	c.reconnectHooksMu.Lock()
	hooks := slices.Clone(c.reconnectHooks)
	c.reconnectHooksMu.Unlock()
	ctx, cancel := c.whileConnected(conn)
	defer cancel()
	var hookErr error
	for _, hook := range hooks {
		if hookErr = hook(ctx, conn); hookErr != nil {
			break
		}
	}
	if err := runSuperseded(ctx, conn); err != nil {
		return errors.Join(err, hookErr)
	}
	return hookErr
}

// RunEnded reports whether the reconnect hooks' run that gave a hook ctx and conn is over: its
// context (whileConnected) ended, or conn is not CONNECTED. It is the one rule for that, which
// runSuperseded and every hook that decides on its own whether a failure is a failure read, so the
// two cannot disagree. The status is read beside the context because the context is cancelled by
// a goroutine of its own: nats.go sets RECONNECTING before that goroutine hears of it, and a
// request made in between fails at once ("outbound buffer limit exceeded", the bus buffers nothing
// while it reconnects), so a hook can see that failure while the context still reads live
// (TestARunWhoseConnectionLeftConnectedIsSuperseded).
func RunEnded(ctx context.Context, conn *nats.Conn) bool {
	return ctx.Err() != nil || conn == nil || conn.Status() != nats.CONNECTED
}

func runSuperseded(ctx context.Context, conn *nats.Conn) error {
	if !RunEnded(ctx, conn) {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", errRunSuperseded, context.Cause(ctx))
	}
	return fmt.Errorf("%w: %w", errRunSuperseded, errRunConnectionLost)
}

var (
	errRunConnectionLost = errors.New("bus: the connection the reconnect hooks ran on left CONNECTED")
	errRunStopped        = errors.New("bus: the client stopped while the reconnect hooks ran")
	errRunSuperseded     = errors.New("bus: the run of the reconnect hooks was superseded")
)

func (c *Client) whileConnected(conn *nats.Conn) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.WithValue(context.Background(), hookRunKey{}, true))
	if conn == nil {
		cancel(errRunConnectionLost)
		return ctx, func() {}
	}
	lost := conn.StatusChanged(nats.DISCONNECTED, nats.RECONNECTING, nats.CLOSED, nats.DRAINING_SUBS, nats.DRAINING_PUBS)
	if conn.Status() != nats.CONNECTED {
		cancel(errRunConnectionLost)
	}
	go func() {
		defer conn.RemoveStatusListener(lost)
		select {
		case _, ok := <-lost:
			if ok {
				cancel(errRunConnectionLost)
			}
		case <-c.stopCh:
			cancel(errRunStopped)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(nil) }
}

func (c *Client) recover() {
	for atomic.CompareAndSwapInt32(&c.recovering, 0, 1) {
		c.recoverUntilHealthy()
		atomic.StoreInt32(&c.recovering, 0)
		if c.stopped() || (c.subscriptionsHealthy() && !c.hooksDue()) {
			return
		}
	}
}

const (
	recoveryFirstBackoff = time.Second
	recoveryMaxBackoff   = 30 * time.Second
)

func (c *Client) recoverUntilHealthy() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	backoff := recoveryFirstBackoff
	for attempt := 1; ; attempt++ {
		if c.stopped() {
			c.log().Info("envoy nats recovery cancelled", slog.String("name", c.name))
			return
		}
		if c.subscriptionsHealthy() && !c.hooksDue() {
			c.log().Info("envoy nats recovery: already healthy", slog.String("name", c.name))
			return
		}
		c.log().Info("envoy nats recovery attempt", slog.String("name", c.name), slog.Int("attempt", attempt))
		failure := "envoy nats recovery reconnect failed"
		pending := false
		var hookErr error
		err := c.ensureConnWithContext(ctx)
		if err == nil {
			failure = "envoy nats recovery resubscribe failed"
			pending, err = c.restoreSubscriptions()
			if !c.stopped() {
				hookErr = c.rewatch()
			}
		}
		attemptErr := errors.Join(err, hookErr)
		if c.stopped() {
			if attemptErr != nil {
				c.log().Info("envoy nats recovery cancelled", slog.String("name", c.name), slog.String("error", attemptErr.Error()))
			} else {
				c.log().Info("envoy nats recovery cancelled", slog.String("name", c.name))
			}
			return
		}
		if attemptErr == nil && !pending {
			c.log().Info("envoy nats recovery successful", slog.String("name", c.name), slog.Int("attempt", attempt))
			return
		}
		if err != nil {
			c.log().Error(failure, slog.String("name", c.name), slog.Int("attempt", attempt), slog.String("error", err.Error()))
		}
		if hookErr != nil {
			if errors.Is(hookErr, errRunSuperseded) {
				c.reportSuperseded(hookErr)
			} else {
				c.reportHookFailure(hookErr)
			}
		}
		backoffEnded := c.ownClock().NewTimer(backoff)
		select {
		case <-c.stopCh:
			backoffEnded.Stop()
			c.log().Info("envoy nats recovery cancelled", slog.String("name", c.name))
			return
		case <-backoffEnded.C():
		}
		backoff = min(backoff*2, recoveryMaxBackoff)
	}
}

func (c *Client) subscriptionsHealthy() bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	for _, subscription := range c.subscriptions {
		if subscription.handler != nil && (subscription.active == nil || !subscription.active.IsValid()) {
			return false
		}
	}
	return connOK
}

// restoreSubscriptions binds again, on the client's current connection, each registration of the
// client that holds no valid subscription, as one on a replaced connection does. A client holds at
// most two: its JetStream one (Subscribe), which Dispatch's delivery intake makes
// (internal/dispatch/delivery), and its core one (SubscribeCore), which a listener's role lane
// (ConnectRoleLane), its session relays' reply subscription (SessionConsumers.SubscribeReplies)
// and cmd/natstail each make on a client of their own. It reports apart from its error whether it
// left one pending: a registration whose bind is in flight is that bind's, which installs it when
// it ends. Nothing failed there, so it is logged at INFO, and the caller's recovery binds the
// registration should that bind fail.
func (c *Client) restoreSubscriptions() (pending bool, err error) {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	c.subscriptionsMu.Lock()
	if c.stopped() {
		c.subscriptionsMu.Unlock()
		return false, errStopped
	}
	// Each registration is attempted, so one that cannot be restored leaves the other delivering. No
	// client of a listener holds a JetStream registration: the listener's subscription to its
	// durable is its receive loop's own, made on the client's connection and never registered here,
	// and the receive loop moves it onto a replaced connection itself (cmd/listener's
	// durableReceiver.resubscribe).
	var errs []error
	var restoring []*recoverableSubscription
	var pendingSubjects []string
	for index := range c.subscriptions {
		subscription := &c.subscriptions[index]
		if subscription.handler == nil || subscription.active.IsValid() {
			continue
		}
		if subscription.binding != nil {
			pendingSubjects = append(pendingSubjects, subscription.subject)
			continue
		}
		subscription.binding = make(chan struct{})
		subscription.refused = false
		subscription.sentOn, subscription.sentReconnects = conn, reconnectsOf(conn)
		restoring = append(restoring, subscription)
	}
	registrations := make([]recoverableSubscription, len(restoring))
	for index, subscription := range restoring {
		registrations[index] = *subscription
	}
	c.subscriptionsMu.Unlock()
	for _, subject := range pendingSubjects {
		c.log().Info("envoy nats resubscribe left to the bind in flight", slog.String("name", c.name), slog.String("subject", subject))
	}
	for index, subscription := range restoring {
		c.log().Info("envoy nats resubscribing", slog.String("name", c.name), slog.String("subject", registrations[index].subject))
		sub, err := bind(registrations[index], conn, js)
		if err := c.endBind(subscription, sub, err, false); err != nil {
			errs = append(errs, err)
		}
	}
	return len(pendingSubjects) > 0, errors.Join(errs...)
}
