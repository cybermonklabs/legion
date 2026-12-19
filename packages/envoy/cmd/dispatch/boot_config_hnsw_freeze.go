package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// hnswFreezeBootConfig holds the hnsw-freeze module's part of bootConfig.
type hnswFreezeBootConfig struct {
	// HNSWFreezeThreshold and HNSWFreezeInterval are absolute age and cadence overrides
	// for process proofs under DISPATCH_TEST_HOOKS. Zero keeps the production policy.
	HNSWFreezeThreshold int64
	HNSWFreezeInterval  time.Duration
}

func resolveBootHNSWFreezeTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.HNSWFreezeInterval > time.Hour {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_INTERVAL=%q (expected at most 1h)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_INTERVAL")))
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")); raw != "" {
		if !boot.TestHooksEnabled {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 || strings.TrimLeft(raw, "0123456789") != "" {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD=%q (expected a positive int64 age)", raw)
		}
		boot.HNSWFreezeThreshold = value
	}
	return boot, nil
}
