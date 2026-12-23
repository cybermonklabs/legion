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

// collectBacklinkCountSettings reads the backlink count's three settings into boot, each refusal
// a problem of its setting's name.
func collectBacklinkCountSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.BacklinkWorkerOff, err = backlinkWorkerOff(env, boot.TestHooksEnabled)
	problems.invalid("DISPATCH_TEST_BACKLINK_WORKER", err)
	boot.BacklinkHoldIssues, err = backlinkHoldIssues(env, boot.TestHooksEnabled)
	problems.invalid("DISPATCH_TEST_BACKLINK_HOLD_ISSUES", err)
	boot.BacklinkCountPasses, err = backlinkCountPasses(env)
	problems.invalid("DISPATCH_BACKLINK_COUNT_PASSES", err)
	return boot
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

// backlinkWorkerOff reads DISPATCH_TEST_BACKLINK_WORKER: `0` runs no mark loop, no fill and no
// sweep of the issue's backlink count in this process, `1` or unset runs them, as a deployment
// does. The setting is refused without DISPATCH_TEST_HOOKS=1, and so is any other value, since a
// value meant as an off in another spelling would leave the loops running under a test that reads
// a process without them.
func backlinkWorkerOff(env settingValues, testHooksEnabled bool) (bool, error) {
	const name = "DISPATCH_TEST_BACKLINK_WORKER"
	switch raw := strings.TrimSpace(env.get(name)); {
	case raw == "":
		return false, nil
	case !testHooksEnabled:
		return false, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	case raw == "0":
		return true, nil
	case raw == "1":
		return false, nil
	default:
		return false, fmt.Errorf("%s=%q (expected 0 or 1)", name, raw)
	}
}

// backlinkHoldIssues reads DISPATCH_TEST_BACKLINK_HOLD_ISSUES: the issue keys, separated by
// commas, that this process's backlink count leaves uncounted from its start until DELETE
// /api/v1/_test/backlink-hold; unset holds none, as a deployment does. The setting is refused
// without DISPATCH_TEST_HOOKS=1, and so is a list with an empty entry, which names no issue.
func backlinkHoldIssues(env settingValues, testHooksEnabled bool) ([]string, error) {
	const name = "DISPATCH_TEST_BACKLINK_HOLD_ISSUES"
	raw := strings.TrimSpace(env.get(name))
	switch {
	case raw == "":
		return nil, nil
	case !testHooksEnabled:
		return nil, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	keys := strings.Split(raw, ",")
	for i, key := range keys {
		if keys[i] = strings.TrimSpace(key); keys[i] == "" {
			return nil, fmt.Errorf("%s=%q (expected issue keys separated by commas)", name, raw)
		}
	}
	return keys, nil
}
