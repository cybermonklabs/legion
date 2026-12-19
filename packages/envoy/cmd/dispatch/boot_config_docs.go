package main

import "time"

// docsBootConfig holds the docs module's part of bootConfig.
type docsBootConfig struct {
	// SettleDelay is how long a document waits after a live change before it settles, zero for the
	// document service's own default; only DISPATCH_TEST_SETTLE_DELAY, under the test hooks, sets it.
	SettleDelay time.Duration
	// MarkWait is how long a mark the browser says it wrote is waited for before the server
	// answers that the document does not hold it, zero for the document service's own 1 s; only
	// DISPATCH_TEST_MARK_WAIT, under the test hooks, sets it.
	MarkWait time.Duration
	// UnrecordedMarkTTL is how long a mark no row records is kept before the settlement sweep
	// expires it, zero for the document service's own minute; only
	// DISPATCH_TEST_UNRECORDED_MARK_TTL, under the test hooks, sets it.
	UnrecordedMarkTTL time.Duration
	// EditNoticeQuiet is how long a document stays quiet after a person's last settled version
	// before its edit notice goes, zero for the document service's own 30 s; only
	// DISPATCH_TEST_EDIT_NOTICE_QUIET, under the test hooks, sets it.
	EditNoticeQuiet time.Duration
	// HoldDecisionsStep keeps the server from running any phase of the decisions step
	// (docs.DecisionStep), at boot or on its tick, so a test driver's command entry point makes the
	// first move; only DISPATCH_TEST_HOLD_DECISIONS_STEP=1, under the test hooks, sets it.
	// kept for one release: decisions-step
	HoldDecisionsStep bool
	// DecisionsStepInterval replaces the tick pause only for a test process.
	// kept for one release: decisions-step
	DecisionsStepInterval time.Duration
	// MaxLiveRooms and MaxDocConnections are DISPATCH_MAX_LIVE_ROOMS and
	// DISPATCH_MAX_DOC_CONNECTIONS, the document service's room and connection caps; zero, unset,
	// is the service's own default.
	MaxLiveRooms      int
	MaxDocConnections int
}

func resolveBootDocsCore(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.MaxLiveRooms, err = positiveSetting(env, "DISPATCH_MAX_LIVE_ROOMS"); err != nil {
		return bootConfig{}, err
	}
	if boot.MaxDocConnections, err = positiveSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS"); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}
