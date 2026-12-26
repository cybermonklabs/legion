//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-10021
package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func (state *startupState) startListenerSessionAccess() (stopService func()) {
	if state.natsClient == nil {
		return func() {}
	}
	client, err := bus.Connect(state.envoyConfig.Envoy.NatsURLs,
		serverClient(bus.WithEnvironment(state.env.lookup), bus.WithName("dispatch-session-access"))...)
	if err != nil {
		slog.Error("dispatch: connect listener session access", "error", err)
		state.exitBoot()
	}
	stop, err := api.ServeListenerSessionAccess(state.ctx, client, state.database, outbox.RecipientMayReadEnvelope, state.listenerHub)
	if err != nil {
		slog.Error("dispatch: serve listener session access", "error", err)
		state.exitBoot()
	}
	return sync.OnceFunc(func() {
		stop()
		closeNATSOnExit(clock.Real(), "listener-session-access", client.Close)
	})
}
