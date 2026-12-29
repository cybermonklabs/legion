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

func (*Client) lifeEndGateForTest() {}

type requeueHooks struct{}

func (*SessionConsumers) requeueFaulted() bool { return false }

func (*SessionConsumers) requeueHeld(context.Context) (held bool, err error) { return false, nil }
