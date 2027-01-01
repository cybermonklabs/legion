//go:build testhooks

package envoybustest

import (
	"context"

	nats "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type ReplyPathHooks = bus.ReplyPathHooks

func WithReplyPathHooks(hooks ReplyPathHooks) ConnectOption {
	return bus.WithReplyPathHooks(hooks)
}

func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	return bus.HoldFirstConnectForTest(gate)
}

func AfterSeverResetForTest(reset func()) (restore func()) {
	return bus.AfterSeverResetForTest(reset)
}

func WithConnectedVersion(read func(context.Context, *nats.Conn) (string, error)) ConnectOption {
	return bus.WithConnectedVersion(read)
}
