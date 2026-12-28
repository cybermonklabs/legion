package main

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

var startObservation = func(lookup func(string) (string, bool), _ *logging.Logger) error {
	for _, setting := range []string{observationAddrSetting, observationHoldSetting} {
		if _, set := lookup(setting); set {
			return fmt.Errorf("%s is a setting of the listener's observation build (the build tag envoy_observation_test), which only tests build; this build refuses it, so unset it", setting)
		}
	}
	return nil
}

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

var observeLoopPass = func(bool) {}

var observeStopAll = func(relayCancelReason) {}

var observeGainStart = func(int) {}

var presenceClock = func() clock.Clock { return clock.Real() }
