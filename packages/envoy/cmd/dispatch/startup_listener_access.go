package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func (state *startupState) startListenerSessionAccess() (stopService func()) {
	if state.natsClient == nil || !state.runner.recordJob(jobListenerAccess) {
		return func() {}
	}
	service, err := envoybus.ConnectSessionAccess("dispatch-session-access", state.envoyConfig.Envoy.NatsURLs, state.env.lookup)
	if err != nil {
		slog.Error("dispatch: connect listener session access", "error", err)
		state.exitBoot()
	}
	stop, err := api.ServeListenerSessionAccess(state.ctx, service, state.database, state.requests,
		state.roleHolderDeps(state.database).RecipientMayReadEnvelope, outbox.ProjectedSummary, state.sessionUses)
	if err != nil {
		slog.Error("dispatch: serve listener session access", "error", err)
		state.exitBoot()
	}
	return sync.OnceFunc(func() {
		stop()
		closeNATSOnExit(clock.Real(), "listener-session-access", service.Close)
	})
}
