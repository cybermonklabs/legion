//go:build testhooks

package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

var testAncestries = map[string][]agentsession.Process{
	"omp":      agentsessiontest.UnderOhMyPi,
	"claude":   agentsessiontest.UnderClaudeCode,
	"codex":    agentsessiontest.UnderCodex,
	"timer":    agentsessiontest.Timer,
	"outlived": agentsessiontest.Outlived,
	"terminal": agentsessiontest.Terminal,
}

func processAncestry() agentsession.Ancestry {
	name, _ := settings.Lookup("ENVOY_TEST_ANCESTRY")
	if name == "" {
		return agentsession.ProcessAncestry
	}
	if name == "unreadable" {
		return func() ([]agentsession.Process, error) { return nil, agentsessiontest.ErrUnreadable }
	}
	processes, ok := testAncestries[name]
	return func() ([]agentsession.Process, error) {
		if !ok {
			return nil, fmt.Errorf("ENVOY_TEST_ANCESTRY names no fake ancestry %q", name)
		}
		return slices.Clone(processes), nil
	}
}

func socketTimeout() time.Duration {
	value, _ := settings.Lookup("ENVOY_TEST_SOCKET_TIMEOUT")
	bound, err := time.ParseDuration(value)
	if err != nil {
		return 0
	}
	return bound
}
