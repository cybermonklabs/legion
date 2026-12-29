package main

import (
	"fmt"
	"strconv"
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
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"))
		} else if value, err := strconv.ParseInt(raw, 10, 64); err != nil || value <= 0 || strings.TrimLeft(raw, "0123456789") != "" {
			problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD=%q (expected a positive int64 age)", raw))
		} else {
			boot.HNSWFreezeThreshold = value
		}
	}
	return boot
}
