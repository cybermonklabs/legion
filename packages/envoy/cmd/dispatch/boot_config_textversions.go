package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type textversionsBootConfig struct {
	SearchFillReadTimeout    time.Duration
	SearchFillLockTimeout    time.Duration
	SearchFillStandbyRetry   time.Duration
	SearchFillShortHold      bool
	SearchFillReleaseTimeout time.Duration
	SearchFillOff            bool
}

func collectBootTextversionsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchFillOff, err = fillOff(env, "DISPATCH_SEARCH_FILL")
	problems.invalid("DISPATCH_SEARCH_FILL", err)
	return boot
}

func collectBootTextversionsFillTimeouts(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", testHookDuration(env, "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", boot.TestHooksEnabled, &boot.SearchFillLockTimeout))
	problems.invalid("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", testHookDuration(env, "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", boot.TestHooksEnabled, &boot.SearchFillReadTimeout))
	return boot
}

func collectBootTextversionsFillStandbyRetry(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", testHookDuration(env, "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", boot.TestHooksEnabled, &boot.SearchFillStandbyRetry))
	return boot
}

func collectBootTextversionsFillReleaseTimeout(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", testHookDuration(env, "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", boot.TestHooksEnabled, &boot.SearchFillReleaseTimeout))
	return boot
}

func collectBootTextversionsTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if lock := boot.SearchFillLockTimeout; lock > 0 && lock < searchFillTableLockTimeoutFloor {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected at least %s: the reads send their lock timeout to Postgres in whole milliseconds, and Postgres reads 0ms as no lock timeout)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT")), searchFillTableLockTimeoutFloor))
	}
	statement, against := searchFillBounds(boot.SearchFillLockTimeout).statement, "the reads' statement timeout"
	if problems.has("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT") {
		statement, against = searchFillBounds(searchFillTableLockTimeoutFloor).statement, "the shortest statement timeout any lock timeout gives"
	}
	if read := boot.SearchFillReadTimeout; read > 0 && read <= statement {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected longer than %s, %s, so that Postgres's own timeouts still end a read before the client's deadline)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT")), statement, against))
	}
	if boot.SearchFillStandbyRetry > textversions.StandbyRetryBound {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY=%q (expected at most %s, a deployment's standby retry: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY")), textversions.StandbyRetryBound))
	}
	problems.invalid("DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", testHookBool(env, "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", boot.TestHooksEnabled, &boot.SearchFillShortHold))
	return boot
}

func collectBootTextversionsReleaseTimeout(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.SearchFillReleaseTimeout > textversions.MaxReleaseTimeout {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected at most %s, a deployment's release: the keyword fill's hold renewal interval, which bounds every release whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT")), textversions.MaxReleaseTimeout))
	}
	return boot
}
