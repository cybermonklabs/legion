//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RunOutboxBeside(t *testing.T, deps core.Deps, publisher outbox.Publisher, options ...func(*outbox.Deps)) {
	t.Helper()
	sending := outbox.Deps{
		Store: deps.Store, Publisher: publisher, Broker: deps.Events,
		Listen: deps.Store.Pool.Listener, Intents: RelayOf(deps), Logger: deps.Logger,
		OwnSubjectEvents: api.ServerBackgroundForTest(DirectServer(deps)).OwnSubjectEvents,
	}
	for _, option := range options {
		option(&sending)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(sending).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the outbox beside the test to return once cancelled", stopped)
	})
}
