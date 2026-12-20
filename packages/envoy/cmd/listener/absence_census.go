package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/census"
)

const absenceCensusEnv = "ENVOY_ABSENCE_CENSUS"

func absenceCensusSetting(value string) (census.Config, error) {
	if value == "" || value == "off" {
		return census.Config{}, nil
	}
	machines := strings.Split(value, ",")
	slices.Sort(machines)
	if !slices.Equal(machines, []string{"envoy-hub", "gke"}) {
		return census.Config{}, fmt.Errorf("%s must be off or gke,envoy-hub (either order)", absenceCensusEnv)
	}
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
