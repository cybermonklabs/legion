package main

import "time"

type storeBootConfig struct {
	MigrateTestRetryBudget time.Duration
}

func collectBootStoreMigrateRetryBudget(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid(migrateTestRetryBudgetSetting, testHookDuration(env, migrateTestRetryBudgetSetting, boot.TestHooksEnabled, &boot.MigrateTestRetryBudget))
	return boot
}
