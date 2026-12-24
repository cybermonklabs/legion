package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/redact"
)

const cursorFillBatchSetting = "DISPATCH_TEST_CURSOR_FILL_BATCH_SIZE"

func collectBootTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	for _, setting := range []struct {
		name   string
		target *time.Duration
	}{
		{"DISPATCH_TEST_SETTLE_DELAY", &boot.SettleDelay},
		{"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", &boot.SettlementResumePeriod},
		{"DISPATCH_TEST_STREAM_KEEP_PERIOD", &boot.StreamKeepPeriod},
		{"DISPATCH_TEST_MARK_WAIT", &boot.MarkWait},
		{"DISPATCH_TEST_UNRECORDED_MARK_TTL", &boot.UnrecordedMarkTTL},
		{"DISPATCH_TEST_ROUTE_ROSTER_TTL", &boot.RouteRosterTTL},
		{"DISPATCH_TEST_CREDENTIAL_CHECK", &boot.CredentialCheck},
		{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", &boot.ListenerTakeoverWindow},
		{"DISPATCH_TEST_DEFINE_BOUND", &boot.DefineBound},
		{"DISPATCH_TEST_HORIZON_STALL_AFTER", &boot.HorizonStallAfter},
		{"DISPATCH_TEST_HORIZON_WARN_EVERY", &boot.HorizonWarnEvery},
		{"DISPATCH_TEST_EDIT_NOTICE_QUIET", &boot.EditNoticeQuiet},
		{migrateTestRetryBudgetSetting, &boot.MigrateTestRetryBudget},
		// kept for one release: decisions-step
		{"DISPATCH_TEST_DECISIONS_STEP_INTERVAL", &boot.DecisionsStepInterval},
		{"DISPATCH_TEST_REDELIVERY_INTERVAL", &boot.RedeliveryInterval},
		{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", &boot.DeliveryReconcileInterval},
		{"DISPATCH_TEST_CI_RECONCILE_INTERVAL", &boot.CIReconcileInterval},
		{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", &boot.ParentPullRequestReadEvery},
		{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", &boot.MaintenanceSweepInterval},
		{"DISPATCH_TEST_HNSW_FREEZE_INTERVAL", &boot.HNSWFreezeInterval},
		{"DISPATCH_TEST_PROCESS_HEARTBEAT", &boot.ProcessHeartbeat},
		{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", &boot.CoverageFillTimeout},
		{"DISPATCH_TEST_COVERAGE_FILL_BACKOFF", &boot.CoverageFillBackoff},
		{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", &boot.CoverageStatementTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", &boot.SearchFillLockTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", &boot.SearchFillReadTimeout},
		{"DISPATCH_TEST_BOOT_REPAIR_RETRY", &boot.BootRepairRetry},
		{"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", &boot.SearchFillStandbyRetry},
		{"DISPATCH_TEST_SEARCH_INDEX_RETRY", &boot.SearchIndexRetry},
		{"DISPATCH_TEST_HTTP_DRAIN", &boot.HTTPDrain},
		{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", &boot.ShutdownProbe},
		{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", &boot.SearchFillReleaseTimeout},
		{"DISPATCH_TEST_RATE_READING_BEFORE_RESET", &boot.RateReadingBeforeReset},
		{"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", &boot.GitHubRatePublishPeriod},
		{"DISPATCH_TEST_OIDC_DISCOVERY_RETRY", &boot.OIDCDiscoveryRetry},
		{"DISPATCH_TEST_POOL_IDLE", &boot.PoolIdle},
	} {
		problems.judge(env, setting.name, "invalid", func(env settingValues) error {
			raw := strings.TrimSpace(env.get(setting.name))
			if raw == "" {
				return nil
			}
			value, err := parseTestHookDuration(setting.name, raw)
			if err != nil {
				return hookGatedRefusal(env, setting.name, err)
			}
			if err := testHookDurationBound(setting.name, raw, value); err != nil {
				return hookGatedRefusal(env, setting.name, err)
			}
			if env.get("DISPATCH_TEST_HOOKS") != "1" {
				return testHooksRequired(setting.name)
			}
			*setting.target = value
			return nil
		})
	}
	problems.judge(env, "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", "invalid", func(env settingValues) error {
		const name = "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return nil
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 || strings.TrimLeft(raw, "0123456789") != "" {
			return hookGatedRefusal(env, name, fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD=%q (expected a positive int64 age)", raw))
		}
		if env.get("DISPATCH_TEST_HOOKS") != "1" {
			return testHooksRequired(name)
		}
		boot.HNSWFreezeThreshold = value
		return nil
	})
	for _, setting := range []struct {
		name   string
		target *clock.Deadline
	}{
		{"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", &boot.DeliveryReconcilePassDeadline},
		{"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", &boot.CIReconcilePassDeadline},
		{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE", &boot.IntakeTakeDeadline},
		{"DISPATCH_TEST_ROOM_QUERY_DEADLINE", &boot.RoomQueryDeadline},
		{"DISPATCH_TEST_ENVOY_CALL_DEADLINE", &boot.EnvoyCallDeadline},
	} {
		problems.judge(env, setting.name, "invalid", func(env settingValues) error {
			return testHookDeadline(env, setting.name, setting.target)
		})
	}
	for _, setting := range []struct {
		name   string
		target *bool
	}{
		{"DISPATCH_TEST_DELIVERY_SHORT_HOLDS", &boot.DeliveryShortHolds},
		{"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", &boot.DeliveryStandbyReports},
		{"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", &boot.SearchFillShortHold},
		{"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", &boot.SearchIndexBackground},
		{blockIndexWakeSetting, &boot.BlockIndexTestWake},
	} {
		problems.judge(env, setting.name, "invalid", func(env settingValues) error {
			return testHookBool(env, setting.name, setting.target)
		})
	}
	for _, setting := range []struct {
		name   string
		target *int
	}{
		{"DISPATCH_TEST_COVERAGE_FILL_FAILURES", &boot.CoverageFillFailures},
		{cursorFillBatchSetting, &boot.CursorFillBatchSize},
	} {
		problems.judge(env, setting.name, "invalid", func(env settingValues) error {
			return testHookCount(env, setting.name, setting.target)
		})
	}
	problems.judge(env, "DISPATCH_TEST_DELIVERY_COMMIT", "invalid", func(env settingValues) error {
		return testHookDeliveryCommit(env, &boot.DeliveryCommit)
	})
	problems.judge(env, "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", "invalid", func(env settingValues) error {
		const name = "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT"
		var read time.Duration
		if err := testHookDuration(env, name, &read); err != nil || read <= searchFillBounds(searchFillTableLockTimeoutFloor).statement {
			return nil
		}
		var lock time.Duration
		if err := testHookDuration(env, "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", &lock); err != nil {
			return nil
		}
		if statement := searchFillBounds(lock).statement; read <= statement {
			return fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected longer than %s, the reads' statement timeout, so that Postgres's own timeouts still end a read before the client's deadline)", strings.TrimSpace(env.get(name)), statement)
		}
		return nil
	})
	problems.judge(env, "DISPATCH_TEST_POOL_BUDGET", "invalid", func(env settingValues) error {
		var err error
		boot.PoolBudget, err = testHookPoolBudget(env)
		return err
	})
	problems.judge(env, "DISPATCH_TEST_GOING_FROZEN_SEARCH", "invalid", func(env settingValues) error {
		const name = "DISPATCH_TEST_GOING_FROZEN_SEARCH"
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return nil
		}
		if env.get("DISPATCH_TEST_HOOKS") != "1" {
			return testHooksRequired(name)
		}
		search, err := api.LoadGoingFrozenSearch(raw)
		if err != nil {
			return fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH=%q: %w", raw, err)
		}
		boot.GoingFrozenSearch = search
		return nil
	})
	problems.judge(env, "DISPATCH_TEST_CUTOVER_HOLD_DIR", "invalid", func(env settingValues) error {
		const name = "DISPATCH_TEST_CUTOVER_HOLD_DIR"
		dir := env.get(name)
		switch {
		case dir == "":
			return nil
		case !startup.CutoverTestHooks:
			return hookGatedRefusal(env, name, fmt.Errorf("%s requires a build with the testhooks tag", name))
		case !filepath.IsAbs(dir):
			return hookGatedRefusal(env, name, fmt.Errorf("%s must name an absolute directory", name))
		case env.get("DISPATCH_TEST_HOOKS") != "1":
			return testHooksRequired(name)
		}
		boot.TestCutoverHoldDirectory = dir
		return nil
	})
	return boot
}

func testHookDurationBound(name, raw string, value time.Duration) error {
	switch name {
	case "DISPATCH_TEST_HNSW_FREEZE_INTERVAL":
		if value > time.Hour {
			return fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_INTERVAL=%q (expected at most 1h)", raw)
		}
	case "DISPATCH_TEST_COVERAGE_FILL_BACKOFF":
		if value > embedqueue.CoverageFirstBackoff {
			return fmt.Errorf("DISPATCH_TEST_COVERAGE_FILL_BACKOFF=%q (expected at most %s, a deployment's first retry bound: a test shortens the wait after a failed fill, never lengthens it)", raw, embedqueue.CoverageFirstBackoff)
		}
	case "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT":
		if value > 0 && value < searchFillTableLockTimeoutFloor {
			return fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected at least %s: the reads send their lock timeout to Postgres in whole milliseconds, and Postgres reads 0ms as no lock timeout)", raw, searchFillTableLockTimeoutFloor)
		}
	case "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT":
		if minimum := searchFillBounds(searchFillTableLockTimeoutFloor).statement; value > 0 && value <= minimum {
			return fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected longer than %s, the shortest statement timeout any lock timeout gives, so that Postgres's own timeouts still end a read before the client's deadline)", raw, minimum)
		}
	case "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY":
		if value > textversions.StandbyRetryBound {
			return fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY=%q (expected at most %s, a deployment's standby retry: a test shortens it, never lengthens it)", raw, textversions.StandbyRetryBound)
		}
	case "DISPATCH_TEST_SEARCH_INDEX_RETRY":
		if value > api.SearchIndexBuildRetry {
			return fmt.Errorf("DISPATCH_TEST_SEARCH_INDEX_RETRY=%q (expected at most %s, a deployment's retry of the background search index build: a test shortens it, never lengthens it)", raw, api.SearchIndexBuildRetry)
		}
	case "DISPATCH_TEST_HTTP_DRAIN":
		if value > httpDrainBeforeDocuments {
			return fmt.Errorf("DISPATCH_TEST_HTTP_DRAIN=%q (expected at most %s, a deployment's drain: what the %s stop grace leaves after the document service's %s budget and a 5s reserve)", raw, httpDrainBeforeDocuments, stopGrace, documentShutdownTimeout)
		}
	case "DISPATCH_TEST_DEFINE_BOUND":
		if value > api.DefineBound {
			return fmt.Errorf("DISPATCH_TEST_DEFINE_BOUND=%q (expected at most %s, a deployment's bound on one Define: a test shortens it, never lengthens it)", raw, api.DefineBound)
		}
	case "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":
		if value > store.HealthProbeTimeout {
			return fmt.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected at most %s, a deployment's probe: the store's own bound on a health probe, which bounds every probe whatever the setting)", raw, store.HealthProbeTimeout)
		}
	case "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT":
		if value > textversions.MaxReleaseTimeout {
			return fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected at most %s, a deployment's release: the keyword fill's hold renewal interval, which bounds every release whatever the setting)", raw, textversions.MaxReleaseTimeout)
		}
	case "DISPATCH_TEST_RATE_READING_BEFORE_RESET":
		if value > githubrate.LastMinute {
			return fmt.Errorf("DISPATCH_TEST_RATE_READING_BEFORE_RESET=%q (expected at most %s, the last-minute reading window)", raw, githubrate.LastMinute)
		}
	case "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD":
		if value > githubrateevents.Interval {
			return fmt.Errorf("DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD=%q (expected at most %s)", raw, githubrateevents.Interval)
		}
	case "DISPATCH_TEST_OIDC_DISCOVERY_RETRY":
		if value > oidcDiscoveryRetryBound {
			return fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)", raw, oidcDiscoveryRetryBound)
		}
	}
	return nil
}

const oidcDiscoveryRetryBound = time.Second

func testHooksRequired(name string) error {
	return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
}

// hookGatedRefusal picks only the words of a refusal that the value's own
// form or bounds decide, so its read of the gate is not recorded: the value
// is refused with the hooks on or off, and ranks as an own-value refusal.
func hookGatedRefusal(env settingValues, name string, valueRefusal error) error {
	if env.unrecorded().get("DISPATCH_TEST_HOOKS") != "1" {
		return testHooksRequired(name)
	}
	return valueRefusal
}

func parseTestHookDuration(name, raw string) (time.Duration, error) {
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s=%q (expected a positive Go duration)", name, raw)
	}
	return value, nil
}

func testHookDuration(env settingValues, name string, target *time.Duration) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	value, err := parseTestHookDuration(name, raw)
	if err != nil {
		return hookGatedRefusal(env, name, err)
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return testHooksRequired(name)
	}
	*target = value
	return nil
}

func testHookDeadline(env settingValues, name string, target *clock.Deadline) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	deadline, err := clock.ParseDeadline(raw)
	if err != nil {
		return hookGatedRefusal(env, name, fmt.Errorf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, raw))
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return testHooksRequired(name)
	}
	*target = deadline
	return nil
}

func usableTestHook(env settingValues, name string, target *string) error {
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return nil
	}
	return testHookURL(env, name, target)
}

func testHookURL(env settingValues, name string, target *string) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if err := credentialURLRefusal(name, "a stand-in's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("%s=%q (expected an absolute http or https URL with a host and no query or fragment)", name, redact.URL(raw))
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return testHooksRequired(name)
	}
	*target = raw
	return nil
}

func testHookBool(env settingValues, name string, target *bool) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return testHooksRequired(name)
	}
	*target = raw == "1"
	return nil
}

func testHookCount(env settingValues, name string, target *int) error {
	if strings.TrimSpace(env.get(name)) == "" {
		return nil
	}
	value, err := positiveSetting(env, name)
	if err != nil {
		return hookGatedRefusal(env, name, err)
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return testHooksRequired(name)
	}
	*target = value
	return nil
}

func testHookPoolBudget(env settingValues) (int, error) {
	const name = "DISPATCH_TEST_POOL_BUDGET"
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return 0, nil
	}
	budget, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || budget < store.MinBudget() {
		return 0, hookGatedRefusal(env, name, fmt.Errorf("%s=%q (expected a whole number of connections, at least store.MinBudget's %d)", name, raw, store.MinBudget()))
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return 0, testHooksRequired(name)
	}
	return budget, nil
}
