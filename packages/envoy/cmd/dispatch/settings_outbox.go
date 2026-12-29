package main

import (
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const outboxLaneWindowSetting = "DISPATCH_OUTBOX_LANE_WINDOW"

var _ = declareSettingGroup(settingGroup{
	Order: 45,
	Settings: []setting{
		{Name: outboxLaneWindowSetting, Default: "`" + strconv.Itoa(outbox.DefaultLaneWindow) + "`", Required: "no",
			Description: "How many of one owner's publishes to one destination (its topics, a session or a dependent issue) the outbox sends as one JetStream fast batch, a whole number from 1 to " + strconv.Itoa(outbox.MaxLaneWindow) + "; `1` sends one publish at a time, each after the one before it is acknowledged. Any other value refuses startup."},
	},
})

func outboxLaneWindow(env settingValues) (int, error) {
	value, err := positiveSetting(env, outboxLaneWindowSetting)
	if err != nil {
		return 0, err
	}
	if value > outbox.MaxLaneWindow {
		return 0, fmt.Errorf("%s=%d (expected at most %d)", outboxLaneWindowSetting, value, outbox.MaxLaneWindow)
	}
	return value, nil
}
