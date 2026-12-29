package main

import (
	"fmt"
	"strings"
	"time"
)

type hnswFreezeBootConfig struct {
	HNSWFreezeThreshold int64
	HNSWFreezeInterval  time.Duration
}

func collectBootHNSWFreezeInterval(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_HNSW_FREEZE_INTERVAL", testHookDuration(env, "DISPATCH_TEST_HNSW_FREEZE_INTERVAL", boot.TestHooksEnabled, &boot.HNSWFreezeInterval))
	return boot
}

func collectBootHNSWFreezeTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.HNSWFreezeInterval > time.Hour {
		problems.invalid("DISPATCH_TEST_HNSW_FREEZE_INTERVAL", fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_INTERVAL=%q (expected at most 1h)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_INTERVAL"))))
	}
	if strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")) != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"))
		} else {
			threshold, _, err := integerSetting(env, "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")
			problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", err)
			boot.HNSWFreezeThreshold = threshold
		}
	}
	return boot
}
