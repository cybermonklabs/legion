package main

import (
	"time"

	"github.com/sjawhar/envoy/clock"
)

type docsBootConfig struct {
	SettleDelay            time.Duration
	SettlementResumePeriod time.Duration
	MarkWait               time.Duration
	UnrecordedMarkTTL      time.Duration
	RoomQueryDeadline      clock.Deadline
	EditNoticeQuiet        time.Duration
	// kept for one release: decisions-step
	HoldDecisionsStep bool
	// kept for one release: decisions-step
	DecisionsStepInterval time.Duration
	MaxLiveRooms          int
	MaxDocConnections     int
}

func collectBootDocsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.MaxLiveRooms, err = positiveSetting(env, "DISPATCH_MAX_LIVE_ROOMS")
	problems.invalid("DISPATCH_MAX_LIVE_ROOMS", err)
	boot.MaxDocConnections, err = positiveSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	return boot
}

func collectBootDocsTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_ROOM_QUERY_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ROOM_QUERY_DEADLINE", boot.TestHooksEnabled, &boot.RoomQueryDeadline))
	return boot
}
