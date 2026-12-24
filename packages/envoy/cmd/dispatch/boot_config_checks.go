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
