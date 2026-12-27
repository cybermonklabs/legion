package main

import "time"

const cursorFillBatchSetting = "DISPATCH_TEST_CURSOR_FILL_BATCH_SIZE"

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
