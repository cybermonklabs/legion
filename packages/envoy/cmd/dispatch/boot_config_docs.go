package main

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
)

type docsBootConfig struct {
	// kept for one release: decisions-step
	readiness.DecisionsStepHold
	MaxLiveRooms          int
	MaxDocConnections     int
	DecisionsStepInterval time.Duration
}

func collectBootDocsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	maxLiveRooms, _, err := integerSetting(env, "DISPATCH_MAX_LIVE_ROOMS")
	boot.MaxLiveRooms = int(maxLiveRooms)
	problems.invalid("DISPATCH_MAX_LIVE_ROOMS", err)
	maxDocConnections, _, err := integerSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	boot.MaxDocConnections = int(maxDocConnections)
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	return boot
}
