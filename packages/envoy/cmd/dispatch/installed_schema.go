package main

import (
	"context"
	"fmt"
	"net/http"
)

const requireKnownSchemaSetting = "DISPATCH_REQUIRE_KNOWN_SCHEMA"

func requireKnownSchema(env settingValues) (bool, error) {
	switch env.get(requireKnownSchemaSetting) {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be 0 or 1", requireKnownSchemaSetting)
	}
}

func (state *startupState) startApplicationServing(handler http.Handler) error {
	if state.boot.MigrateStep && !state.gate.awaitRegistration(state.ctx, handler) {
		return context.Canceled
	}
	return state.database.WithInstalledSchemaReady(state.ctx, func() error {
		if state.boot.MigrateStep {
			state.observer.Mount(mountedMethods())
			state.gate.served.Store(&handler)
		} else {
			state.serveErr = startServing(state.cancel, state.server, state.listener)
		}
		if state.visibilityListener != nil {
			startServingOn(state.cancel, state.server, state.serveErr, state.visibilityListener)
		}
		return nil
	})
}
