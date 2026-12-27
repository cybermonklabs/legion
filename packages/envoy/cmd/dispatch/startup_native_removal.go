package main

import (
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/listenerwire"
)

func (state *startupState) connectNativeRemoval() (closeRemoval func()) {
	identity, dispatchs := strings.CutPrefix(state.boot.NATSInboxPrefix, listenerwire.CatchupDispatchInboxPrefix)
	if state.boot.NATSDisabled || !dispatchs {
		return func() {}
	}
	conn, err := envoybus.ConnectNativeRemoval("dispatch-native-removal", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSInboxPrefix)
	if err != nil {
		slog.Error("dispatch: connect the native follow removal", "error", err)
		state.exitBoot()
	}
	state.nativeRemoval = api.NewBusNativeRemoval(conn, identity, state.met)
	return func() { closeNATSOnExit(clock.Real(), "native-removal", conn.Close) }
}

func (state *startupState) probeNativeRemoval(latch *api.Latch) {
	ctx, remover := state.ctx, state.nativeRemoval
	if remover == nil {
		reason := api.ProbeInboxPrefixUnset
		if state.boot.NATSDisabled {
			reason = api.ProbeNATSDisabled
		}
		latch.SetProbes(api.UnsentProbes(reason))
		return
	}
	go func() {
		for ctx.Err() == nil {
			changed := remover.ConnectionChanged()
			if remover.Connected() {
				if probes := remover.Probe(ctx); ctx.Err() == nil {
					latch.SetProbes(probes)
				}
			}
			select {
			case <-ctx.Done():
			case <-changed:
			}
		}
	}()
}
