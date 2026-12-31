//go:build !testhooks

package bus

import (
	"context"

	"github.com/nats-io/nats.go"
)

func awaitFirstConnectGate() {}

func afterSeverReset() {}

func (*Client) streamReadStepForTest(streamReadStep) {}

func beforeHeldStateRead(*nats.Conn) {}

type clientTestHooks struct{}

func (*Client) afterInstallForTest(*nats.Conn) {}

func (*Client) beforeFailedReleaseForTest() {}

func (*Client) lifeEndGateForTest() {}

type coreSubscriptionHooks struct{}

func (*Client) beforeCoreSubscriptionForTest() {}

func (*Client) afterCoreSubscriptionForTest(*nats.Subscription) {}

type requeueHooks struct{}

func (*SessionConsumers) requeueHooksNow() requeueHooks { return requeueHooks{} }

func (requeueHooks) faulted() bool { return false }

func (requeueHooks) held(context.Context) (held bool, err error) { return false, nil }
