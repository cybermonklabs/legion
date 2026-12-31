//go:build !testhooks

package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func awaitFirstConnectGate() {}

func afterSeverReset() {}

func (*Client) streamReadStepForTest(streamReadStep) {}

func beforeHeldStateRead(*nats.Conn) {}

type clientTestHooks struct{}

func (*Client) afterInstallForTest(*nats.Conn) {}

func (*Client) beforeFailedReleaseForTest() {}

func (*Client) lifeEndGateForTest() {}

type requeueHooks struct{}

func (*SessionConsumers) requeueHooksNow() requeueHooks { return requeueHooks{} }

func (requeueHooks) faulted() bool { return false }

func (requeueHooks) held(context.Context) (held bool, err error) { return false, nil }

func (requeueHooks) kept(context.Context) error { return nil }

func (requeueHooks) read(*jetstream.ConsumerInfo) {}
