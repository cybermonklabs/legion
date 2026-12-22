package main

import (
	"slices"
	"strings"
	"testing"
)

func TestTheAbsenceCensusSettingIsOffUnlessItNamesBothMachines(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "off"} {
		if config, err := absenceCensusSetting(value); err != nil || config.Enabled {
			t.Errorf("disabled census setting: %+v, %v", config, err)
		}
	}
	for _, value := range []string{"gke,envoy-hub", "envoy-hub,gke"} {
		if config, err := absenceCensusSetting(value); err != nil || !config.Enabled || !slices.Equal(config.Machines, []string{"envoy-hub", "gke"}) {
			t.Errorf("enabled census setting %q: %+v, %v", value, config, err)
		}
	}
	for _, value := range []string{"1", "on", "true", "gke", "gke,gke", ",gke", "gke, envoy-hub", "laptop,desktop", "gke,laptop", "envoy-hub,laptop"} {
		if config, err := absenceCensusSetting(value); err == nil || config.Enabled || !strings.Contains(err.Error(), absenceCensusEnv) {
			t.Errorf("bad census setting %q: %+v, %v; want a refusal naming %s", value, config, err, absenceCensusEnv)
		}
	}
}
