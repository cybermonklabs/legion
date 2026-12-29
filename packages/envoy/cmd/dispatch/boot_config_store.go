package main

import (
	"fmt"
	"strings"
	"time"
)

type storeBootConfig struct {
	DBSampleInterval       time.Duration
	DBSizeInterval         time.Duration
	DBSizeRetry            time.Duration
	MigrateTestRetryBudget time.Duration
}

func collectBootStoreDatabaseReadDurations(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_DB_SAMPLE_INTERVAL", testHookDuration(env, "DISPATCH_TEST_DB_SAMPLE_INTERVAL", boot.TestHooksEnabled, &boot.DBSampleInterval))
	problems.invalid("DISPATCH_TEST_DB_SIZE_INTERVAL", testHookDuration(env, "DISPATCH_TEST_DB_SIZE_INTERVAL", boot.TestHooksEnabled, &boot.DBSizeInterval))
	problems.invalid("DISPATCH_TEST_DB_SIZE_RETRY", testHookDuration(env, "DISPATCH_TEST_DB_SIZE_RETRY", boot.TestHooksEnabled, &boot.DBSizeRetry))
	return boot
}

func collectBootStoreMigrateRetryBudget(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid(migrateTestRetryBudgetSetting, testHookDuration(env, migrateTestRetryBudgetSetting, boot.TestHooksEnabled, &boot.MigrateTestRetryBudget))
	return boot
}

func checkBootStoreDatabaseSizeRetry(env settingValues, boot bootConfig, problems *settingProblems) {
	if boot.DBSizeRetry > time.Minute {
		problems.invalid("DISPATCH_TEST_DB_SIZE_RETRY", fmt.Errorf("DISPATCH_TEST_DB_SIZE_RETRY=%q (expected at most 1m0s: a test shortens the retry without changing the daily size interval)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DB_SIZE_RETRY"))))
	}
}
