//go:build testhooks

package bus

import (
	"context"
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsversion"
)

// NewHubGateForTest is NewHubGate checking rule in place of the hub's own rule, which is unset
// until a release hold or the first fixed build, for a test of a service on the hub.
func NewHubGateForTest(service natsversion.Service, rule natsversion.HubRule, connections ...func() *nats.Conn) *HubGate {
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return rule.Refusal(ctx, service, read)
	}, connections)
}

var firstConnectGate atomic.Pointer[<-chan struct{}]

func awaitFirstConnectGate() {
	if gate := firstConnectGate.Load(); gate != nil {
		<-*gate
	}
}

func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	previous := firstConnectGate.Swap(&gate)
	return func() { firstConnectGate.Store(previous) }
}

func (c *Client) AwaitingConnectionForTest() bool { return c.awaitingFirstConnection() }

var severResetHook atomic.Pointer[func()]

func afterSeverReset() {
	if reset := severResetHook.Load(); reset != nil {
		(*reset)()
	}
}

func AfterSeverResetForTest(reset func()) (restore func()) {
	previous := severResetHook.Swap(&reset)
	return func() { severResetHook.Store(previous) }
}

func (c *Client) streamReadStepForTest(step streamReadStep) {
	if hook := streamReadStepHook.Load(); hook != nil {
		(*hook)(c, step)
	}
}

var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

var heldStateReadBegins atomic.Pointer[func(conn *nats.Conn)]

func beforeHeldStateRead(conn *nats.Conn) {
	if begins := heldStateReadBegins.Load(); begins != nil {
		(*begins)(conn)
	}
}

type clientTestHooks struct {
	lifeEndGate         func()
	afterInstall        func(*nats.Conn)
	beforeFailedRelease func()
}

func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.testHooks.afterInstall != nil {
		c.testHooks.afterInstall(nc)
	}
}

func (c *Client) beforeFailedReleaseForTest() {
	if c.testHooks.beforeFailedRelease != nil {
		c.testHooks.beforeFailedRelease()
	}
}

func (c *Client) lifeEndGateForTest() {
	if c != nil && c.testHooks.lifeEndGate != nil {
		c.testHooks.lifeEndGate()
	}
}

type requeueHooks struct {
	fault func() bool
	hold  func(ctx context.Context) error
}

func (s *SessionConsumers) SetRequeueHold(hold func(ctx context.Context) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.hold = hold
}

func (s *SessionConsumers) SetRequeueFault(fault func() bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.fault = fault
}

func (s *SessionConsumers) requeueHooksNow() requeueHooks {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.requeueHooks
}

func (h requeueHooks) faulted() bool { return h.fault != nil && h.fault() }

func (h requeueHooks) held(ctx context.Context) (held bool, err error) {
	if h.hold == nil {
		return false, nil
	}
	return true, h.hold(ctx)
}
