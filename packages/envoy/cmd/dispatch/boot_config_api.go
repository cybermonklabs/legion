package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type apiBootConfig struct {
	DefineBound time.Duration
	Writing     writingSettings
}

func collectBootAPITestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.DefineBound > api.DefineBound {
		problems.invalid("DISPATCH_TEST_DEFINE_BOUND", fmt.Errorf("DISPATCH_TEST_DEFINE_BOUND=%q (expected at most %s, a deployment's bound on one Define: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DEFINE_BOUND")), api.DefineBound))
	}
	return boot
}

func collectBootAPIFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Writing = resolveWritingSettings(env, boot.TestHooksEnabled, problems)
	return boot
}
