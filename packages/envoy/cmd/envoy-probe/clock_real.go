//go:build !envoy_observation_test

package main

import (
	"fmt"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/clock"
)

// observation is the probe's clock and control in every build but the observation build
// (clock_observation.go, the tag envoy_observation_test, which only tests build): the real clock,
// and no control, so no /test/ route is served anywhere. It refuses ENVOY_PROBE_CONTROL_ADDR, the
// observation build's setting, so a deployment that names it learns at the start that this build
// serves no control.
func observation(lookup func(string) (string, bool)) (clock.Clock, func(*probe.Probe) error, error) {
	if _, set := lookup(probe.ControlAddrSetting); set {
		return nil, nil, fmt.Errorf("%s is a setting of the probe's observation build (the build tag envoy_observation_test), which only tests build; this build refuses it, so unset it", probe.ControlAddrSetting)
	}
	return clock.Real(), nil, nil
}
