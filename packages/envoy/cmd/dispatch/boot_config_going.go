package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type goingBootConfig struct {
	// Answerer is where the server generates text (DISPATCH_ANSWERER, and the DISPATCH_AZURE_CHAT_*
	// or DISPATCH_CHAT_* settings of the place it names), checked whole; an empty Place is no
	// model configured, which the server says at boot rather than refusing to start.
	Answerer answererConfig
	// GoingFrozenSearch is the card's frozen seeding search (api.Deps.GoingFrozenSearch), nil for
	// none; only DISPATCH_TEST_GOING_FROZEN_SEARCH, under the test hooks, sets it.
	GoingFrozenSearch *api.GoingFrozenSearch
}

func resolveBootGoingTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_GOING_FROZEN_SEARCH")); raw != "" {
		if !boot.TestHooksEnabled {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_GOING_FROZEN_SEARCH")
		}
		if boot.GoingFrozenSearch, err = api.LoadGoingFrozenSearch(raw); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH=%q: %w", raw, err)
		}
	}
	return boot, nil
}

func resolveBootGoingFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	boot.Answerer, err = resolveAnswerer(env, boot.Embedder.Place)
	if err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func fillGoingDepsInput(boot bootConfig, input *api.GoingDepsInput) {
	input.GoingFrozenSearch = boot.GoingFrozenSearch
}
