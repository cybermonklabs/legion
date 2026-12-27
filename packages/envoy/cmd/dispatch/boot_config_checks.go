package main

import (
	"time"

	"github.com/sjawhar/envoy/clock"
)

type checksBootConfig struct {
	VerdictAppID            string
	CIReconcileInterval     time.Duration
	CIReconcileAtStart      bool
	CIReconcilePassDeadline clock.Deadline
}

func collectBootChecksReconcileInterval(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_CI_RECONCILE_INTERVAL", testHookDuration(env, "DISPATCH_TEST_CI_RECONCILE_INTERVAL", boot.TestHooksEnabled, &boot.CIReconcileInterval))
	return boot
}

func collectBootChecksTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.CIReconcilePassDeadline))
	return boot
}

func collectBootChecksFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	return boot
}

func collectBootChecksReconcileAtStart(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_CI_RECONCILE_AT_START", testHookBool(env, "DISPATCH_TEST_CI_RECONCILE_AT_START", boot.TestHooksEnabled, &boot.CIReconcileAtStart))
	return boot
}
