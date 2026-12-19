package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// apiBootConfig holds the api module's part of bootConfig.
type apiBootConfig struct {
	// DefineBound is how long one Define may run, zero for the server's own 150 seconds
	// (api.DefineBound); only DISPATCH_TEST_DEFINE_BOUND, under the test hooks, sets it, and only
	// shorter.
	DefineBound time.Duration
	// Writing is Rewrite and Define (DISPATCH_REVIEWER_RULES, the DISPATCH_REWRITE_DEFINE_MODEL_*
	// settings and DISPATCH_MODEL_DEPLOYMENT_QUOTAS) and a test process's stand-in model and test
	// models (DISPATCH_TEST_MODEL_URL and DISPATCH_TEST_MODELS*), checked whole.
	Writing writingSettings
}

func resolveBootAPITestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.DefineBound > api.DefineBound {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_DEFINE_BOUND=%q (expected at most %s, a deployment's bound on one Define: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DEFINE_BOUND")), api.DefineBound)
	}
	return boot, nil
}

func resolveBootAPIFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	boot.Writing, err = resolveWritingSettings(env, boot.TestHooksEnabled, boot.Answerer)
	if err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}
