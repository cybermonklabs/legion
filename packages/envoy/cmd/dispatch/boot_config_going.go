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
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE"))
		} else if search, err := api.LoadGoingFrozenSearch(raw); err != nil {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE", fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE=%q: %w", raw, err))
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
