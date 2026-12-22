package main

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// backlinkCountPassesShipped is the fill's passes this build ships, DISPATCH_BACKLINK_COUNT_PASSES
// unset, and backlinkCountPassesMost the most the setting takes: each pass holds a connection of
// the shared pool and a backend for a whole count, beside the reads the processes serve. Two, not
// one: at production's cost of a first count, about 0.42 ms a link, one pass at a time needs about
// 200 s for the 477,000 links of the first 40 issues in the fill's order, and the fill must count
// issues among them within 3 minutes of the worker's start.
const (
	backlinkCountPassesShipped = 2
	backlinkCountPassesMost    = 8
)

var _ = declareSettingGroup(settingGroup{
	Order: 97,
	Settings: []setting{
		{Name: "DISPATCH_BACKLINK_COUNT_PASSES", Default: fmt.Sprintf("`%d`", backlinkCountPassesShipped), Required: "no",
			Description: fmt.Sprintf("How many count passes the backlink count's fill (`refs.RunBacklinkFill`) runs at once for one count definition, across every process of it: each count transaction of a pass holds one of that many slots, transaction advisory locks of the definition, so the processes of one build run that many between them, each on a connection of the shared pool for the whole of one issue's count. A whole number from 1 to %d; any other value refuses the start. A process runs no more passes than a quarter of its shared pool's connections, and at least 1, and logs the number it runs (`dispatch: backlink count fill passes`).", backlinkCountPassesMost)},
	},
})

// backlinkCountPasses reads DISPATCH_BACKLINK_COUNT_PASSES, with whitespace at either end ignored:
// unset or empty, the passes this build ships; otherwise a whole number from 1 to
// backlinkCountPassesMost, and anything else refuses the start, naming the setting.
func backlinkCountPasses(env settingValues) (int, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_BACKLINK_COUNT_PASSES"))
	if raw == "" {
		return backlinkCountPassesShipped, nil
	}
	passes, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || passes < 1 || passes > backlinkCountPassesMost {
		return 0, fmt.Errorf("DISPATCH_BACKLINK_COUNT_PASSES=%q (expected a whole number from 1 to %d)", raw, backlinkCountPassesMost)
	}
	return passes, nil
}

// backlinkFillPasses is the passes a process's fill runs, of setting, DISPATCH_BACKLINK_COUNT_PASSES
// as backlinkCountPasses read it, over a shared pool of shared connections: no more than a quarter
// of them, since each pass holds one for a whole count and the requests read through the rest, and
// at least 1. It logs the number to logger.
func backlinkFillPasses(setting int, shared int32, logger *slog.Logger) int {
	passes := max(1, min(setting, int(shared)/4))
	logger.Info("dispatch: backlink count fill passes", "passes", passes,
		"setting", "DISPATCH_BACKLINK_COUNT_PASSES", "value", setting, "shared_pool", shared)
	return passes
}
