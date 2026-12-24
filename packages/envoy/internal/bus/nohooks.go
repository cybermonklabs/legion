//go:build !testhooks

package bus

import "github.com/nats-io/nats.go"

func awaitFirstConnectGate() {}

func afterSeverReset() {}

func (*Client) streamReadStepForTest(streamReadStep) {}

type clientTestHooks struct{}

func (*Client) afterInstallForTest(*nats.Conn) {}

func (*Client) lifeEndGateForTest() {}
