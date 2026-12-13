package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/census"
)

// absenceCensusEnv enables the census with the two expected registering listener machine ids.
// It stays off until the deployments both run a token-writing build and storage's row with the
// census term is merged.
const absenceCensusEnv = "ENVOY_ABSENCE_CENSUS"

func absenceCensusSetting(value string) (census.Config, error) {
	if value == "" || value == "off" {
		return census.Config{}, nil
	}
	machines := strings.Split(value, ",")
	if len(machines) != 2 {
		return census.Config{}, fmt.Errorf("%s must be off or the two expected listener machine ids, separated by a comma", absenceCensusEnv)
	}
	for _, machine := range machines {
		if machine == "" || strings.TrimSpace(machine) != machine || bus.CheckListenerMachineID(machine) != nil {
			return census.Config{}, fmt.Errorf("%s contains an invalid listener machine id", absenceCensusEnv)
		}
	}
	if machines[0] == machines[1] {
		return census.Config{}, fmt.Errorf("%s must name two different listener machine ids", absenceCensusEnv)
	}
	slices.Sort(machines)
	return census.Config{Enabled: true, Machines: machines}, nil
}

// absenceCensusTickBuild is set only by a listener process test's build, through -ldflags -X,
// as storeRequestWaitBuild is. No deployed build sets it, and no environment setting reads it.
var absenceCensusTickBuild string

func absenceCensusTestOptions() []census.Option {
	if absenceCensusTickBuild == "" {
		return nil
	}
	tick, err := time.ParseDuration(absenceCensusTickBuild)
	if err != nil || tick <= 0 {
		panic("main.absenceCensusTickBuild must be a positive duration")
	}
	return []census.Option{census.WithTick(tick)}
}
