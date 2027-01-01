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

	"github.com/sjawhar/envoy/clock"
)

func (c *Client) callbacks() connectCallbacks {
	callbacks := connectCallbacks{
		reconnected:  c.queueReconnect,
		disconnected: c.onDisconnect,
		closed:       c.onClosed,
		asyncErr:     c.onAsyncError,
		state:        c.noteConnection,
	}
	if c.observer != nil {
		callbacks.tryFailed = c.observer.tryFailed
	}
	return callbacks
}

func (c *Client) queueReconnect(nc *nats.Conn) {
	c.heard.reconnected(nc)
	c.heardConnectionChange()
	c.countConnectionEvent(nc)
	c.reconnectQueueMu.Lock()
	c.reconnectQueue = append(c.reconnectQueue, nc)
	running := c.reconnectRunning
	c.reconnectRunning = true
	c.reconnectQueueMu.Unlock()
	if running {
		return
	}
	if !c.runEventWork(c.workThroughReconnects) {
		c.reconnectQueueMu.Lock()
		clear(c.reconnectQueue)
		c.reconnectQueue = nil
		c.reconnectRunning = false
		c.reconnectQueueMu.Unlock()
	}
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
	for _, core := range c.coreSubscriptions {
		core.refused = false
		core.sentOn, core.sentReconnects = nc, reconnects
	}
	c.subscriptionsMu.Unlock()
}

func (c *Client) workThroughReconnects(ctx context.Context) {
	for {
		c.reconnectQueueMu.Lock()
		if ctx.Err() != nil {
			clear(c.reconnectQueue)
			c.reconnectQueue = nil
			c.reconnectRunning = false
			c.reconnectQueueMu.Unlock()
			return
		}
		if len(c.reconnectQueue) == 0 {
			c.reconnectRunning = false
			c.reconnectQueueMu.Unlock()
			return
		}
		nc := c.reconnectQueue[0]
		c.reconnectQueue[0] = nil
		c.reconnectQueue = c.reconnectQueue[1:]
		c.reconnectQueueMu.Unlock()
		c.onReconnect(ctx, nc)
	}
}

func (c *Client) onClosed(nc *nats.Conn, written <-chan struct{}) {
	c.closedHookForTest()
	c.heard.forget(nc)
	c.heardConnectionChange()
	c.runEventWork(c.recoverWithin)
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

func (c *Client) onReconnect(ctx context.Context, nc *nats.Conn) {
	if ctx.Err() != nil {
		return
	}
	if c.stopped() {
		c.closeStopped(ctx, nc)
		return
	}
	pending, restoreErr := c.restoreSubscriptions(ctx)
	if errors.Is(restoreErr, errStopped) {
		c.closeStopped(ctx, nc)
		return
	}
	if restoreErr != nil && ctx.Err() == nil {
		c.log().Error("envoy nats resubscribe failed", slog.String("name", c.name), slog.String("error", restoreErr.Error()))
	}
	if c.stopped() || ctx.Err() != nil {
		return
	}
	hookErr := c.rewatchWithin(ctx)
	if hookErr != nil {
		if c.stopped() || ctx.Err() != nil {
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
	if ctx.Err() != nil {
		return
	}
	if pending || restoreErr != nil || hookErr != nil {
		c.runEventWork(c.recoverWithin)
	}
}

func (c *Client) closeStopped(ctx context.Context, nc *nats.Conn) {
	if ctx.Err() != nil {
		return
	}
	c.mu.Lock()
	current, drained := nc == c.Conn, c.drainedReconnects
	c.mu.Unlock()
	if current {
		reconnects, answered := readWithin(ctx, nc, func() uint64 { return nc.Stats().Reconnects })
		if !answered {
			return
		}
		current = reconnects == drained
	}
	if !current {
		markClosing(nc)
		nc.Close()
	}
}

type reconnectHook struct {
	run            func(context.Context, *nats.Conn) error
	succeededOn    *nats.Conn
	succeededEvent uint64
}

func (c *Client) AddReconnectHook(hook func(ctx context.Context, conn *nats.Conn) error) {
	if hook == nil {
		return
	}
	c.reconnectHooksMu.Lock()
	c.reconnectHooks = append(c.reconnectHooks, &reconnectHook{run: hook})
	c.reconnectHooksMu.Unlock()
}

func (c *Client) AddDisconnectHook(hook func()) {
	if hook == nil {
		return
	}
	c.reconnectHooksMu.Lock()
	c.disconnectHooks = append(c.disconnectHooks, hook)
	c.reconnectHooksMu.Unlock()
}

func (c *Client) onDisconnect(nc *nats.Conn) {
	c.heardConnectionChange()
	if nc != c.Connection() {
		return
	}
	c.reconnectHooksMu.Lock()
	hooks := slices.Clone(c.disconnectHooks)
	c.reconnectHooksMu.Unlock()
	for _, hook := range hooks {
		hook()
	}
}

func (c *Client) AddDrainHook(hook func(ctx context.Context)) {
	if hook == nil {
		return
	}
	c.reconnectHooksMu.Lock()
	c.drainHooks = append(c.drainHooks, hook)
	c.reconnectHooksMu.Unlock()
}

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
	return c.rewatchWithin(c.eventContext())
}

func (c *Client) rewatchWithin(events context.Context) error {
	c.rewatchMu.Lock()
	defer c.rewatchMu.Unlock()
	c.mu.Lock()
	conn, eventsCount := c.Conn, c.connEvents
	due := eventsCount != c.hookedEvents
	c.mu.Unlock()
	if !due || events.Err() != nil {
		return nil
	}
	defer c.endHookRun()
	if err := c.runReconnectHooksWithin(events, conn, eventsCount); err != nil {
		if errors.Is(err, errRunSuperseded) {
			return err
		}
		c.mu.Lock()
		c.lastHookErr = err
		c.mu.Unlock()
		return err
	}
	c.mu.Lock()
	c.hookedEvents = eventsCount
	c.lastHookErr = nil
	if c.connEvents == eventsCount {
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

func (c *Client) runReconnectHooks(conn *nats.Conn, event uint64) error {
	return c.runReconnectHooksWithin(c.eventContext(), conn, event)
}

func (c *Client) runReconnectHooksWithin(events context.Context, conn *nats.Conn, event uint64) error {
	c.reconnectHooksMu.Lock()
	hooks := slices.Clone(c.reconnectHooks)
	c.reconnectHooksMu.Unlock()
	ctx, cancel := c.whileConnectedWithin(events, conn)
	defer cancel()
	var hookErrs []error
	var succeeded []*reconnectHook
	for _, hook := range hooks {
		if RunEnded(ctx, conn) {
			break
		}
		if hook.succeededOn == conn && hook.succeededEvent == event {
			continue
		}
		if err := hook.run(ctx, conn); err != nil {
			hookErrs = append(hookErrs, err)
		} else {
			succeeded = append(succeeded, hook)
		}
	}
	hookErr := errors.Join(hookErrs...)
	if err := runSuperseded(ctx, conn); err != nil {
		return errors.Join(err, hookErr)
	}
	for _, hook := range succeeded {
		hook.succeededOn, hook.succeededEvent = conn, event
	}
	return hookErr
}

func RunEnded(ctx context.Context, conn *nats.Conn) bool {
	if ctx.Err() != nil || conn == nil {
		return true
	}
	status, answered := readStatusWithin(ctx, conn)
	return !answered || status != nats.CONNECTED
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
	return c.whileConnectedWithin(c.eventContext(), conn)
}

func (c *Client) whileConnectedWithin(events context.Context, conn *nats.Conn) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.WithValue(context.Background(), hookRunKey{}, true))
	if conn == nil {
		cancel(errRunConnectionLost)
		return ctx, func() {}
	}
	stopEvents := context.AfterFunc(events, func() { cancel(errRunStopped) })
	ended := func() error {
		if events.Err() != nil {
			return errRunStopped
		}
		return errRunConnectionLost
	}
	lost, listening := statusChangedWithin(events, conn, nats.DISCONNECTED, nats.RECONNECTING, nats.CLOSED, nats.DRAINING_SUBS, nats.DRAINING_PUBS)
	if !listening {
		cancel(ended())
		return ctx, func() { stopEvents() }
	}
	if status, answered := readStatusWithin(events, conn); !answered {
		cancel(ended())
	} else if status != nats.CONNECTED {
		cancel(errRunConnectionLost)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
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
	return ctx, func() {
		cancel(nil)
		stopEvents()
		<-done
	}
}

func (c *Client) recover() {
	c.recoverWithin(c.eventContext())
}

func (c *Client) recoverWithin(events context.Context) {
	for atomic.CompareAndSwapInt32(&c.recovering, 0, 1) {
		c.recoverUntilHealthy(events)
		atomic.StoreInt32(&c.recovering, 0)
		if c.stopped() || events.Err() != nil || (c.subscriptionsHealthy(events) && !c.hooksDue()) {
			return
		}
	}
}

const (
	recoveryFirstBackoff = time.Second
	recoveryMaxBackoff   = 30 * time.Second
)

func (c *Client) recoverUntilHealthy(events context.Context) {
	ctx, cancel := context.WithCancel(events)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-c.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer func() {
		cancel()
		<-stopped
	}()

	backoff := recoveryFirstBackoff
	for attempt := 1; ; attempt++ {
		if c.stopped() || ctx.Err() != nil {
			c.log().Info("envoy nats recovery cancelled", slog.String("name", c.name))
			return
		}
		if c.subscriptionsHealthy(ctx) && !c.hooksDue() {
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
			pending, err = c.restoreSubscriptions(ctx)
			if !c.stopped() && ctx.Err() == nil {
				hookErr = c.rewatchWithin(events)
			}
		}
		attemptErr := errors.Join(err, hookErr)
		if c.stopped() || ctx.Err() != nil {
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
		case <-ctx.Done():
			backoffEnded.Stop()
			c.log().Info("envoy nats recovery cancelled", slog.String("name", c.name))
			return
		case <-backoffEnded.C():
		}
		backoff = min(backoff*2, recoveryMaxBackoff)
	}
}

func (c *Client) subscriptionsHealthy(ctx context.Context) bool {
	connOK := false
	if conn := c.Connection(); conn != nil {
		status, answered := readStatusWithin(ctx, conn)
		connOK = answered && status != nats.CLOSED
	}
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	for subscription := range c.subscriptions {
		if subscription.handler != nil && (subscription.active == nil || !subscription.active.IsValid()) {
			return false
		}
	}
	return connOK
}

func (c *Client) restoreSubscriptions(ctx context.Context) (pending bool, err error) {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	reconnects, answered := readWithin(ctx, conn, func() uint64 { return reconnectsOf(conn) })
	if !answered {
		return false, unansweredEnd(ctx)
	}
	c.subscriptionsMu.Lock()
	if c.stopped() {
		c.subscriptionsMu.Unlock()
		return false, errStopped
	}
	var errs []error
	var restoring []*recoverableSubscription
	var pendingSubjects []string
	for subscription := range c.subscriptions {
		if subscription.handler == nil || subscription.active.IsValid() {
			continue
		}
		if subscription.binding != nil {
			pendingSubjects = append(pendingSubjects, subscription.subject)
			continue
		}
		subscription.binding = make(chan struct{})
		subscription.refused = false
		subscription.sentOn, subscription.sentReconnects = conn, reconnects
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
		if ctx.Err() != nil {
			errs = append(errs, c.endBind(subscription, nil, ctx.Err(), false))
			continue
		}
		c.log().Info("envoy nats resubscribing", slog.String("name", c.name), slog.String("subject", registrations[index].subject))
		if err := c.bindOn(ctx, conn, js, registrations[index], subscription); err != nil {
			errs = append(errs, err)
		}
	}
	return len(pendingSubjects) > 0, errors.Join(errs...)
}

func (c *Client) bindOn(ctx context.Context, conn *nats.Conn, js servedJetStream, registration recoverableSubscription, subscription *recoverableSubscription) error {
	binding := retainRequest(ctx, conn)
	if binding.refused {
		return c.endBind(subscription, nil, nats.ErrConnectionClosed, false)
	}
	bound := make(chan error, 1)
	go func() {
		defer binding.returned()
		sub, err := bind(registration, conn, js)
		bound <- c.endBind(subscription, sub, err, false)
	}()
	select {
	case err := <-bound:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
