package main

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/cmd/envoy-probe/probe"
)

var observation = func(lookup func(string) (string, bool)) (clock.Clock, func(*probe.Probe) error, error) {
	if _, set := lookup(probe.ControlAddrSetting); set {
		return nil, nil, fmt.Errorf("%s is a setting of the probe's observation build (the build tag envoy_observation_test), which only tests build; this build refuses it, so unset it", probe.ControlAddrSetting)
	}
	return clock.Real(), nil, nil
}
