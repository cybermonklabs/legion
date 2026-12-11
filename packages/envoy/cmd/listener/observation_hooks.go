//go:build !envoy_observation_test

package main

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
)

// The observation hooks of every build but the observation build (observation_hooks_control.go,
// the tag envoy_observation_test, which only tests build): every barrier passes at once, nothing is
// observed, and nothing here allocates. The listener's start refuses the observation build's
// settings, naming each, and serves no control route.

// startObservation refuses ENVOY_OBSERVATION_ADDR and ENVOY_OBSERVATION_HOLD, naming the one set:
// no build a deployment runs takes them.
func startObservation(lookup func(string) (string, bool), _ *logging.Logger) error {
	for _, setting := range []string{observationAddrSetting, observationHoldSetting} {
		if _, set := lookup(setting); set {
			return fmt.Errorf("%s is a setting of the listener's observation build (the build tag envoy_observation_test), which only tests build; this build refuses it, so unset it", setting)
		}
	}
	return nil
}

// observationStopsWith does nothing: this build holds no barrier for the listener's stop to release.
func observationStopsWith(context.Context) {}

// observeSessionConsumers installs no pull observer.
func observeSessionConsumers(*bus.SessionConsumers) {}

// observeRunStart records nothing.
func observeRunStart(context.Context, string, <-chan struct{}) {}

// observeRunExit records nothing.
func observeRunExit(context.Context, relayCancelReason) {}

// observeRelayBeforeRestart passes relay-before-restart at once, and reports that nothing held it.
func observeRelayBeforeRestart(context.Context, string) bool { return false }

// observeRelayAfterRestart passes relay-after-restart-before-pull at once, and reports that
// nothing held it.
func observeRelayAfterRestart(context.Context, string, observedBoundary) bool { return false }

// observeRelayStartBeforeRecord passes relay-start-after-judgment-before-record at once.
func observeRelayStartBeforeRecord(context.Context, observationPoint) {}

// observeRegistrationBeforeEntryWrite passes registration-after-mark-before-entry-write at once.
func observeRegistrationBeforeEntryWrite(context.Context, string) {}

// observeBindHolderRead records nothing.
func observeBindHolderRead(uint64) {}

// observeBeforeBind passes listener-before-bind at once.
func observeBeforeBind(context.Context) {}

// observeBeforeHealthCheck passes listener-before-health-check at once.
func observeBeforeHealthCheck(context.Context) {}

// observeBeforeOwnershipDrain passes listener-before-ownership-drain at once.
func observeBeforeOwnershipDrain(context.Context) {}

// observeLoopPass records nothing.
func observeLoopPass(bool) {}

// observeStopAll records nothing.
func observeStopAll(relayCancelReason) {}

// observeGainStart records nothing.
func observeGainStart(int) {}

// observeCensus passes each boundary of the census at once and records nothing.
func observeCensus(context.Context, string, observedCensus) {}

// observeFloor passes each boundary of the floor counting's commit at once and records nothing.
func observeFloor(context.Context, string, observedFloor) {}

// observeCensusStore keeps nothing: this build serves no report of the census record.
func observeCensusStore(*censusstate.Store) {}

// presenceClock is the clock the presence observer's cycles run on: the real one.
func presenceClock() clock.Clock { return clock.Real() }

// censusListClock is the clock the census's schedule of consumer-list reads runs on: the real one.
func censusListClock() clock.Clock { return clock.Real() }

// bindingMetricClock affects only metric freshness, never delivery or probe deadlines.
func bindingMetricClock() clock.Clock { return clock.Real() }

func observeBindingReadSettled(observedBindingEvidence, error) {}

// observeBindingProbe installs no control in a normal build.
func observeBindingProbe(func() error) {}

// Normal builds retain no publication fixture state or request context.
func observePublicationFixtures(*listenerDeps)          {}
func observePublicationContext(context.Context, string) {}
