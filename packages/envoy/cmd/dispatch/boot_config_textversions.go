package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// textversionsBootConfig holds the textversions module's part of bootConfig.
type textversionsBootConfig struct {
	// SearchFillReadTimeout is the client's own deadline on each read of the keyword fill's
	// deferral line (searchFillTableHoldsRow), zero for the one searchFillBounds gives, four seconds
	// past the statement timeout; only DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT, under the test hooks,
	// sets it, so an end-to-end test can stage it past its run and leave each read to Postgres's own
	// timeouts, however slowly a loaded machine dials. resolveBootConfig refuses one that is not
	// past the statement timeout, so no setting orders the client's deadline before Postgres's.
	SearchFillReadTimeout time.Duration
	// SearchFillLockTimeout is the lock timeout of each read the keyword fill's deferral line makes
	// at boot (searchFillTableRows), zero for searchFillTableLockTimeout's five seconds; the
	// statement timeout and the client's deadline keep their margins past it (searchFillBounds).
	// Only DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT, under the test hooks, sets it, since a test whose
	// boot meets a locked or a slow table waits each bound out; resolveBootConfig refuses one below
	// searchFillTableLockTimeoutFloor.
	SearchFillLockTimeout time.Duration
	// SearchFillStandbyRetry replaces the keyword fill's interval between tries for its hold.
	// Zero keeps the default of 10 s. Only DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY, under the
	// test hooks, sets it, so an end-to-end test can watch for an unexpected fill over several retries.
	SearchFillStandbyRetry time.Duration
	// SearchFillReleaseTimeout bounds the keyword fill's release of its hold as the process stops
	// (textversions.Config.ReleaseTimeout), zero for the hold's renewal interval, five seconds; only
	// DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT, under the test hooks, sets it, since a test whose
	// database stops answering at shutdown waits the release out. resolveBootConfig refuses one
	// longer than that interval (textversions.MaxReleaseTimeout), so it can only shorten the
	// release.
	SearchFillReleaseTimeout time.Duration
	// SearchFillOff is DISPATCH_SEARCH_FILL=off: this process does not start the keyword fill
	// (textversions.Run), so it takes no hold and writes no row of search_text_versions or its
	// cursor. Unset or on, it starts the fill.
	SearchFillOff bool
}

func resolveBootTextversionsCore(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.SearchFillOff, err = fillOff(env, "DISPATCH_SEARCH_FILL"); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootTextversionsTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if lock := boot.SearchFillLockTimeout; lock > 0 && lock < searchFillTableLockTimeoutFloor {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected at least %s: the reads send their lock timeout to Postgres in whole milliseconds, and Postgres reads 0ms as no lock timeout)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT")), searchFillTableLockTimeoutFloor)
	}
	if read, statement := boot.SearchFillReadTimeout, searchFillBounds(boot.SearchFillLockTimeout).statement; read > 0 && read <= statement {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected longer than %s, the reads' statement timeout, so that Postgres's own timeouts still end a read before the client's deadline)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT")), statement)
	}
	if boot.SearchFillStandbyRetry > textversions.StandbyRetryBound {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY=%q (expected at most %s, a deployment's standby retry: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY")), textversions.StandbyRetryBound)
	}
	return boot, nil
}

func resolveBootTextversionsReleaseTimeout(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.SearchFillReleaseTimeout > textversions.MaxReleaseTimeout {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected at most %s, a deployment's release: the keyword fill's hold renewal interval, which bounds every release whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT")), textversions.MaxReleaseTimeout)
	}
	return boot, nil
}
