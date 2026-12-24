package main

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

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

func backlinkFillPasses(setting int, shared int32, logger *slog.Logger) int {
	passes := max(1, min(setting, int(shared)/4))
	logger.Info("dispatch: backlink count fill passes", "passes", passes,
		"setting", "DISPATCH_BACKLINK_COUNT_PASSES", "value", setting, "shared_pool", shared)
	return passes
}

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
