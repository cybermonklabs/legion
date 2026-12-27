package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/redact"
)

const cursorFillBatchSetting = "DISPATCH_TEST_CURSOR_FILL_BATCH_SIZE"

func collectBootTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.TestHooksEnabled {
		boot.SafeDeleteHooks = &safedeletehooks.Switches{}
	}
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
		problems.invalid(setting.name, testHookDuration(env, setting.name, boot.TestHooksEnabled, setting.target))
	}
	if boot.HNSWFreezeInterval > time.Hour {
		problems.invalid("DISPATCH_TEST_HNSW_FREEZE_INTERVAL", fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_INTERVAL=%q (expected at most 1h)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_INTERVAL"))))
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"))
		} else if value, err := strconv.ParseInt(raw, 10, 64); err != nil || value <= 0 || strings.TrimLeft(raw, "0123456789") != "" {
			problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD=%q (expected a positive int64 age)", raw))
		} else {
			boot.HNSWFreezeThreshold = value
		}
	}
	indexUpkeepTestSettings(env, &boot, problems)
	problems.invalid("DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.DeliveryReconcilePassDeadline))
	problems.invalid("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.CIReconcilePassDeadline))
	problems.invalid("DISPATCH_TEST_INTAKE_TAKE_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", boot.TestHooksEnabled, &boot.IntakeTakeDeadline))
	problems.invalid("DISPATCH_TEST_DELIVERY_SHORT_HOLDS", testHookBool(env, "DISPATCH_TEST_DELIVERY_SHORT_HOLDS", boot.TestHooksEnabled, &boot.DeliveryShortHolds))
	problems.invalid("DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", testHookBool(env, "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", boot.TestHooksEnabled, &boot.DeliveryStandbyReports))
	problems.invalid("DISPATCH_TEST_ROOM_QUERY_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ROOM_QUERY_DEADLINE", boot.TestHooksEnabled, &boot.RoomQueryDeadline))
	problems.invalid("DISPATCH_TEST_ENVOY_CALL_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ENVOY_CALL_DEADLINE", boot.TestHooksEnabled, &boot.EnvoyCallDeadline))
	boot.TestRouteHooks = testRouteHooks(env, boot.TestHooksEnabled, problems)
	finalLog, err := finalMetricsLog(env)
	problems.invalid("DISPATCH_FINAL_METRICS_LOG", err)
	boot.FinalMetricsLog = finalLog
	problems.invalid("DISPATCH_TEST_OIDC_GIVE_UP", testHookDeadline(env, "DISPATCH_TEST_OIDC_GIVE_UP", boot.TestHooksEnabled, &boot.OIDCGiveUp))
	if boot.CoverageFillBackoff > embedqueue.CoverageFirstBackoff {
		problems.invalid("DISPATCH_TEST_COVERAGE_FILL_BACKOFF", fmt.Errorf("DISPATCH_TEST_COVERAGE_FILL_BACKOFF=%q (expected at most %s, a deployment's first retry bound: a test shortens the wait after a failed fill, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_COVERAGE_FILL_BACKOFF")), embedqueue.CoverageFirstBackoff))
	}
	problems.invalid("DISPATCH_TEST_COVERAGE_FILL_FAILURES", testHookCount(env, "DISPATCH_TEST_COVERAGE_FILL_FAILURES", boot.TestHooksEnabled, &boot.CoverageFillFailures))
	problems.invalid("DISPATCH_TEST_DELIVERY_COMMIT", testHookDeliveryCommit(env, boot.TestHooksEnabled, &boot.DeliveryCommit))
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
	if boot.SearchIndexRetry > api.SearchIndexBuildRetry {
		problems.invalid("DISPATCH_TEST_SEARCH_INDEX_RETRY", fmt.Errorf("DISPATCH_TEST_SEARCH_INDEX_RETRY=%q (expected at most %s, a deployment's retry of the background search index build: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_INDEX_RETRY")), api.SearchIndexBuildRetry))
	}
	problems.invalid("DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", testHookBool(env, "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", boot.TestHooksEnabled, &boot.SearchIndexBackground))
	problems.invalid(blockIndexWakeSetting, testHookBool(env, blockIndexWakeSetting, boot.TestHooksEnabled, &boot.BlockIndexTestWake))
	problems.invalid(cursorFillBatchSetting, testHookCount(env, cursorFillBatchSetting, boot.TestHooksEnabled, &boot.CursorFillBatchSize))
	if boot.HTTPDrain > httpDrainBeforeDocuments {
		problems.invalid("DISPATCH_TEST_HTTP_DRAIN", fmt.Errorf("DISPATCH_TEST_HTTP_DRAIN=%q (expected at most %s, a deployment's drain: what the %s stop grace leaves after the document service's %s budget and a 5s reserve)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HTTP_DRAIN")), httpDrainBeforeDocuments, stopGrace, documentShutdownTimeout))
	}
	if boot.DefineBound > api.DefineBound {
		problems.invalid("DISPATCH_TEST_DEFINE_BOUND", fmt.Errorf("DISPATCH_TEST_DEFINE_BOUND=%q (expected at most %s, a deployment's bound on one Define: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DEFINE_BOUND")), api.DefineBound))
	}
	if boot.ShutdownProbe > store.HealthProbeTimeout {
		problems.invalid("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected at most %s, a deployment's probe: the store's own bound on a health probe, which bounds every probe whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT")), store.HealthProbeTimeout))
	}
	if boot.SearchFillReleaseTimeout > textversions.MaxReleaseTimeout {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected at most %s, a deployment's release: the keyword fill's hold renewal interval, which bounds every release whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT")), textversions.MaxReleaseTimeout))
	}
	if boot.RateReadingBeforeReset > githubrate.LastMinute {
		problems.invalid("DISPATCH_TEST_RATE_READING_BEFORE_RESET", fmt.Errorf("DISPATCH_TEST_RATE_READING_BEFORE_RESET=%q (expected at most %s, the last-minute reading window)",
			strings.TrimSpace(env.get("DISPATCH_TEST_RATE_READING_BEFORE_RESET")), githubrate.LastMinute))
	}
	if boot.GitHubRatePublishPeriod > githubrateevents.Interval {
		const name = "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD"
		problems.invalid(name, fmt.Errorf("%s=%q (expected at most %s)", name, env.get(name), githubrateevents.Interval))
	}
	if boot.OIDCDiscoveryRetry > oidcDiscoveryRetryBound {
		problems.invalid("DISPATCH_TEST_OIDC_DISCOVERY_RETRY", fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_OIDC_DISCOVERY_RETRY")), oidcDiscoveryRetryBound))
	}
	budget, err := testHookPoolBudget(env, boot.TestHooksEnabled)
	problems.invalid("DISPATCH_TEST_POOL_BUDGET", err)
	boot.PoolBudget = budget
	const cutoverHold = "DISPATCH_TEST_CUTOVER_HOLD_DIR"
	if dir := env.get(cutoverHold); dir != "" {
		switch {
		case !boot.TestHooksEnabled:
			problems.invalid(cutoverHold, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", cutoverHold))
		case !startup.CutoverTestHooks:
			problems.invalid(cutoverHold, fmt.Errorf("%s requires a build with the testhooks tag", cutoverHold))
		case !filepath.IsAbs(dir):
			problems.invalid(cutoverHold, fmt.Errorf("%s must name an absolute directory", cutoverHold))
		default:
			boot.TestCutoverHoldDirectory = dir
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_GOING_FROZEN_SEARCH")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_GOING_FROZEN_SEARCH"))
		} else if search, err := api.LoadGoingFrozenSearch(raw); err != nil {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH", fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH=%q: %w", raw, err))
		} else {
			boot.GoingFrozenSearch = search
		}
	}
	return boot
}

func indexUpkeepTestSettings(env settingValues, boot *bootConfig, problems *settingProblems) {
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_DATABASE_GAUGE_FILE")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_DATABASE_GAUGE_FILE", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_DATABASE_GAUGE_FILE"))
		} else {
			boot.DatabaseGaugeFile = raw
		}
	}
	for _, setting := range []struct {
		name          string
		target        *time.Duration
		least, most   time.Duration
		postgresWaits bool
	}{
		{"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL", &boot.IndexUpkeep.Interval, 0, indexupkeep.Interval, false},
		// Both reach PostgreSQL as a lock_timeout in whole milliseconds, which reads 0ms as none.
		{"DISPATCH_TEST_INDEX_UPKEEP_REBUILD_WAIT", &boot.IndexUpkeep.RebuildWait, time.Millisecond, indexupkeep.RebuildWait, true},
		{"DISPATCH_TEST_INDEX_UPKEEP_OPTION_WAIT", &boot.IndexUpkeep.OptionWait, time.Millisecond, indexupkeep.OptionWait, true},
	} {
		if err := testHookDuration(env, setting.name, boot.TestHooksEnabled, setting.target); err != nil {
			problems.invalid(setting.name, err)
			continue
		}
		if value := *setting.target; value > 0 && (value < setting.least || value > setting.most) {
			why := "a test shortens it, never lengthens it"
			if setting.postgresWaits {
				why += ", and PostgreSQL takes it in whole milliseconds"
			}
			problems.invalid(setting.name, fmt.Errorf("%s=%q (expected a Go duration of at least %s and at most %s: %s)",
				setting.name, strings.TrimSpace(env.get(setting.name)), max(setting.least, time.Nanosecond), setting.most, why))
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT"))
		} else if value, err := strconv.ParseInt(raw, 10, 64); err != nil || value <= 0 || strings.TrimLeft(raw, "0123456789") != "" {
			problems.invalid("DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT", fmt.Errorf("DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT=%q (expected a positive int64 age)", raw))
		} else {
			boot.IndexUpkeep.NearLimit = value
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_INDEX_UPKEEP_RETIRED")); raw != "" {
		if !boot.TestHooksEnabled {
			problems.invalid("DISPATCH_TEST_INDEX_UPKEEP_RETIRED", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INDEX_UPKEEP_RETIRED"))
		} else {
			boot.IndexUpkeep.ExtraRetired = retiredIndexEntries(raw, problems)
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES")); raw != "" {
		switch {
		case !boot.TestHooksEnabled:
			problems.invalid("DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES", fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES"))
		case raw != "1":
			problems.invalid("DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES", fmt.Errorf("DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES=%q (expected 1)", raw))
		default:
			boot.IndexUpkeep.NoPasses = true
		}
	}
}

func retiredIndexEntries(raw string, problems *settingProblems) []string {
	var entries []string
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		schema, name, found := strings.Cut(entry, ".")
		if !found || schema == "" || name == "" || strings.Contains(entry, "*") {
			problems.invalid("DISPATCH_TEST_INDEX_UPKEEP_RETIRED", fmt.Errorf("DISPATCH_TEST_INDEX_UPKEEP_RETIRED=%q: the entry %q is no <schema>.<index> as the catalog spells it", raw, entry))
			return nil
		}
		entries = append(entries, entry)
	}
	return entries
}

const oidcDiscoveryRetryBound = time.Second

func testHookDuration(env settingValues, name string, testHooksEnabled bool, target *time.Duration) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fmt.Errorf("%s=%q (expected a positive Go duration)", name, raw)
	}
	*target = value
	return nil
}

func testHookDeadline(env settingValues, name string, testHooksEnabled bool, target *clock.Deadline) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	deadline, err := clock.ParseDeadline(raw)
	if err != nil {
		return fmt.Errorf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, raw)
	}
	*target = deadline
	return nil
}

func testHookURL(env settingValues, name string, testHooksEnabled bool, target *string) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	if err := credentialURLRefusal(name, "a stand-in's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("%s=%q (expected an absolute http or https URL with a host and no query or fragment)", name, redact.URL(raw))
	}
	*target = raw
	return nil
}

func testHookBool(env settingValues, name string, testHooksEnabled bool, target *bool) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	*target = raw == "1"
	return nil
}

func testHookCount(env settingValues, name string, testHooksEnabled bool, target *int) error {
	if strings.TrimSpace(env.get(name)) == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	value, err := positiveSetting(env, name)
	if err != nil {
		return err
	}
	*target = value
	return nil
}

func testHookPoolBudget(env settingValues, testHooksEnabled bool) (int, error) {
	const name = "DISPATCH_TEST_POOL_BUDGET"
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return 0, nil
	}
	if !testHooksEnabled {
		return 0, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	budget, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || budget < store.MinBudget() {
		return 0, fmt.Errorf("%s=%q (expected a whole number of connections, at least store.MinBudget's %d)", name, raw, store.MinBudget())
	}
	return budget, nil
}
