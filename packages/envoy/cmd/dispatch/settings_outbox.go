package main

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	outboxLaneWindowSetting = "DISPATCH_OUTBOX_LANE_WINDOW"
	defaultOutboxLaneWindow = 200
	// JetStream takes at most 1,000 messages in one fast batch.
	maxOutboxLaneWindow = 1000
)

var _ = declareSettingGroup(settingGroup{
	Order: 45,
	Settings: []setting{
		{Name: outboxLaneWindowSetting, Default: "`200`", Required: "no",
			Description: "How many of one lane's topic publishes the outbox sends as one JetStream fast batch, a whole number from 1 to 1000; `1` sends one publish at a time, each after the one before it is acknowledged. Any other value refuses startup."},
	},
})

func outboxLaneWindow(env settingValues) (int, error) {
	raw := strings.TrimSpace(env.get(outboxLaneWindowSetting))
	if raw == "" {
		return defaultOutboxLaneWindow, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || value < 1 || value > maxOutboxLaneWindow {
		return 0, fmt.Errorf("%s=%q (expected a whole number from 1 to %d)", outboxLaneWindowSetting, raw, maxOutboxLaneWindow)
	}
	return value, nil
}
