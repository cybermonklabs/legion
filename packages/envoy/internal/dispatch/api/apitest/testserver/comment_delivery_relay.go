//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func RunOutboxBeside(t *testing.T, deps core.Deps, publisher outbox.Publisher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, Intents: RelayOf(deps), Logger: deps.Logger,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the outbox beside the test to return once cancelled", stopped)
	})
}
