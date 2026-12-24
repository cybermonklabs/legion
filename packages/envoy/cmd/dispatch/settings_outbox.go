package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const outboxLaneWindowSetting = "DISPATCH_OUTBOX_LANE_WINDOW"

var _ = declareSettingGroup(settingGroup{
	Order: 45,
	Settings: []setting{
		{Name: outboxLaneWindowSetting, Default: "`" + strconv.Itoa(outbox.DefaultLaneWindow) + "`", Required: "no",
			Description: "How many of one lane's topic publishes the outbox sends as one JetStream fast batch, a whole number from 1 to " + strconv.Itoa(outbox.MaxLaneWindow) + "; `1` sends one publish at a time, each after the one before it is acknowledged. Any other value refuses startup."},
	},
})

func outboxLaneWindow(env settingValues) (int, error) {
	raw := strings.TrimSpace(env.get(outboxLaneWindowSetting))
	if raw == "" {
		return outbox.DefaultLaneWindow, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || value < 1 || value > outbox.MaxLaneWindow {
		return 0, fmt.Errorf("%s=%q (expected a whole number from 1 to %d)", outboxLaneWindowSetting, raw, outbox.MaxLaneWindow)
	}
	return value, nil
}
