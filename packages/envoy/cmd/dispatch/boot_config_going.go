package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type goingBootConfig struct {
	GoingFrozenSearch *api.GoingFrozenSearch
	Decision          decisionConfig
}

func collectBootGoingTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_GOING_FROZEN_SEARCH")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_GOING_FROZEN_SEARCH"))
		} else if search, err := api.LoadGoingFrozenSearch(raw); err != nil {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH", fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH=%q: %w", raw, err))
		} else {
			boot.GoingFrozenSearch = search
		}
	}
	return boot
}

func collectBootGoingFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Decision = resolveDecisionModel(env, problems)
	return boot
}

func fillGoingDepsInput(boot bootConfig, input *api.GoingDepsInput) {
	input.Decider = newDecider(boot.Decision)
	input.GoingFrozenSearch = boot.GoingFrozenSearch
	input.GoingRunEvents = api.NewGoingRunEventSignal()
}
