package main

import (
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// checksBootConfig holds the checks module's part of bootConfig.
type checksBootConfig struct {
	// VerdictAppID is DISPATCH_VERDICT_APP_ID or, when it is blank, DISPATCH_REVIEWER_APP_ID.
	// Configure the same App as the listener's ENVOY_VERDICT_APP_ID to keep its suites out of CI.
	// Set or empty, the CI reconcile pass records only the suites whose App can hold a head
	// (contracts.GithubSuiteCanHold).
	VerdictAppID string
	// CIReconcileInterval is how often the CI reconcile pass runs, zero for cireconcile.Interval's
	// five minutes; only DISPATCH_TEST_CI_RECONCILE_INTERVAL, under the test hooks, sets it, since
	// no process-level test can wait five minutes for a pass.
	CIReconcileInterval time.Duration
	// CIReconcileAtStart makes the CI reconcile loop tick at startup instead of waiting one
	// interval. Only DISPATCH_TEST_CI_RECONCILE_AT_START=1, under the test hooks, sets it.
	CIReconcileAtStart bool
	// CIReconcilePassDeadline replaces each pass's interval bound with a test's give-up moment
	// (cireconcile.Reconciler.PassDeadline). Its zero value keeps the interval bound.
	// Only DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE, under the test hooks, sets it.
	// The loop's period stays CIReconcileInterval, even when a test allows a longer pass.
	CIReconcilePassDeadline clock.Deadline
}

func resolveBootChecksTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if err := testHookDeadline(env, "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.CIReconcilePassDeadline); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootChecksFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.VerdictAppID, err = verdictAppID(env); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}
