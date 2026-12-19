package api

// PROBE (scratch ref only): main's server, with main's outbox run beside it as cmd/dispatch runs
// one in production, or with none (main's test servers run none).

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func probeLatencyServer(t *testing.T, withOutbox bool) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	if withOutbox {
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			outbox.New(outbox.Deps{
				Store: served.deps.Store, Publisher: acceptingPublisher{}, Broker: events.NewBroker(),
				Listen:     served.deps.Store.Pool.Listener,
				RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{},
			}).Run(ctx)
		}()
		testcleanup.Add(t, func() {
			cancel()
			<-stopped
		})
	}
	return handler, database, served
}
