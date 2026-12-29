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
			Integer:     &integerRule{Min: 1, Max: outbox.MaxLaneWindow, Expected: fmt.Sprintf("a whole number from 1 to %d", outbox.MaxLaneWindow)},
			Description: "How many of one owner's publishes to one destination (its topics, a session or a dependent issue) the outbox sends as one JetStream fast batch, a whole number from 1 to " + strconv.Itoa(outbox.MaxLaneWindow) + "; `1` sends one publish at a time, each after the one before it is acknowledged. Any other value refuses startup."},
	},
})

func outboxLaneWindow(env settingValues) (int, error) {
	value, _, err := integerSetting(env, outboxLaneWindowSetting)
	if err != nil {
		return 0, err
	}
	return int(value), nil
}
