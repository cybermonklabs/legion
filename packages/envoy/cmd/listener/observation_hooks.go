package main

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

var relayLifecycleBuild string

var startObservation = refuseProductionObservation

func refuseProductionObservation(lookup func(string) (string, bool), _ *logging.Logger) error {
	if relayLifecycleBuild != "" {
		return fmt.Errorf("main.relayLifecycleBuild requires the listener's observation build")
	}
	for _, setting := range []string{observationAddrSetting, observationHoldSetting, observationClockStartSetting, observationKeptWalksSetting} {
		if _, set := lookup(setting); set {
			return fmt.Errorf("%s is a setting of the listener's observation build (the build tag envoy_observation_test), which only tests build; this build refuses it, so unset it", setting)
		}
	}
	return nil
}

var observeEventLogStart = func(func(string) (string, bool)) {}

var observeV1Socket = func(net.Listener) {}

var observationStopsWith = func(context.Context) {}

var observeSessionConsumers = func(*bus.SessionConsumers) {}

var observeRunStart = func(context.Context, string, <-chan struct{}) {}

var observeRunExit = func(context.Context, relayCancelReason) {}

var observeRelayBeforeRestart = func(context.Context, string) bool { return false }

var observeRelayAfterRestart = func(context.Context, string, observedBoundary) bool { return false }

var observeRelayStartBeforeRecord = func(context.Context, observationPoint) {}

var observeRegistrationBeforeEntryWrite = func(context.Context, string) {}

var observeBindHolderRead = func(uint64) {}

var observeBeforeBind = func(context.Context) {}

var observeBeforeHealthCheck = func(context.Context) {}

var observeBeforeOwnershipDrain = func(context.Context) {}

var observeBeforePresenceExit = func() {}

var observeBeforeKVLoopsWait = func() {}

var observeBeforeDrain = func() {}

var observeLoopPass = func(bool) {}

var observeStopAll = func(relayCancelReason) {}

var observeGainStart = func(int) {}

var presenceClock = func() clock.Clock { return clock.Real() }

var keptWalksClock = func() clock.Clock { return clock.Real() }

var relayTokenNow = func() func() time.Time { return nil }

var configureRelaySocketObservation = func(*relaySockets) {}

var newRelaySocketObservation func(*relaySocket) *relaySocketObservation
