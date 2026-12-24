package main

import "time"

type storeBootConfig struct {
	MigrateTestRetryBudget time.Duration
	CursorFillBatchSize    int
}

func collectBootStoreMigrateRetryBudget(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid(migrateTestRetryBudgetSetting, testHookDuration(env, migrateTestRetryBudgetSetting, boot.TestHooksEnabled, &boot.MigrateTestRetryBudget))
	return boot
}

func collectBootStoreCursorFillBatch(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid(cursorFillBatchSetting, testHookCount(env, cursorFillBatchSetting, boot.TestHooksEnabled, &boot.CursorFillBatchSize))
	return boot
}
