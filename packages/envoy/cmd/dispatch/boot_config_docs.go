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
	StoreDeliveryLimit     time.Duration
	EditNoticeQuiet        time.Duration
	// kept for one release: decisions-step
	HoldDecisionsStep bool
	// kept for one release: decisions-step
	DecisionsStepInterval time.Duration
	MaxLiveRooms          int
	MaxDocConnections     int
	BlockIndexTestWake    bool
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

func collectBootDocsSettleDurations(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_SETTLE_DELAY", testHookDuration(env, "DISPATCH_TEST_SETTLE_DELAY", boot.TestHooksEnabled, &boot.SettleDelay))
	problems.invalid("DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", testHookDuration(env, "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", boot.TestHooksEnabled, &boot.SettlementResumePeriod))
	return boot
}

func collectBootDocsMarkDurations(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_MARK_WAIT", testHookDuration(env, "DISPATCH_TEST_MARK_WAIT", boot.TestHooksEnabled, &boot.MarkWait))
	problems.invalid("DISPATCH_TEST_UNRECORDED_MARK_TTL", testHookDuration(env, "DISPATCH_TEST_UNRECORDED_MARK_TTL", boot.TestHooksEnabled, &boot.UnrecordedMarkTTL))
	problems.invalid("DISPATCH_TEST_STORE_DELIVERY_LIMIT", testHookDuration(env, "DISPATCH_TEST_STORE_DELIVERY_LIMIT", boot.TestHooksEnabled, &boot.StoreDeliveryLimit))
	return boot
}

func collectBootDocsEditNoticeQuiet(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_EDIT_NOTICE_QUIET", testHookDuration(env, "DISPATCH_TEST_EDIT_NOTICE_QUIET", boot.TestHooksEnabled, &boot.EditNoticeQuiet))
	return boot
}

// kept for one release: decisions-step
func collectBootDocsDecisionsStepInterval(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_DECISIONS_STEP_INTERVAL", testHookDuration(env, "DISPATCH_TEST_DECISIONS_STEP_INTERVAL", boot.TestHooksEnabled, &boot.DecisionsStepInterval))
	return boot
}

func collectBootDocsTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_ROOM_QUERY_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ROOM_QUERY_DEADLINE", boot.TestHooksEnabled, &boot.RoomQueryDeadline))
	return boot
}

func collectBootDocsBlockIndexWake(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid(blockIndexWakeSetting, testHookBool(env, blockIndexWakeSetting, boot.TestHooksEnabled, &boot.BlockIndexTestWake))
	return boot
}

// kept for one release: decisions-step
func collectBootDocsHoldDecisionsStep(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_HOLD_DECISIONS_STEP", testHookBool(env, "DISPATCH_TEST_HOLD_DECISIONS_STEP", boot.TestHooksEnabled, &boot.HoldDecisionsStep))
	return boot
}
