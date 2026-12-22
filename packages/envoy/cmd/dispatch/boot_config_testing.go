package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/redact"
)

func resolveBootTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	for _, setting := range []struct {
		name   string
		target *time.Duration
	}{
		{"DISPATCH_TEST_SETTLE_DELAY", &boot.SettleDelay},
		{"DISPATCH_TEST_MARK_WAIT", &boot.MarkWait},
		{"DISPATCH_TEST_UNRECORDED_MARK_TTL", &boot.UnrecordedMarkTTL},
		{"DISPATCH_TEST_ROUTE_ROSTER_TTL", &boot.RouteRosterTTL},
		{"DISPATCH_TEST_CREDENTIAL_CHECK", &boot.CredentialCheck},
		{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", &boot.ListenerTakeoverWindow},
		{"DISPATCH_TEST_DEFINE_BOUND", &boot.DefineBound},
		{"DISPATCH_TEST_HORIZON_STALL_AFTER", &boot.HorizonStallAfter},
		{"DISPATCH_TEST_HORIZON_WARN_EVERY", &boot.HorizonWarnEvery},
		{"DISPATCH_TEST_EDIT_NOTICE_QUIET", &boot.EditNoticeQuiet},
		{"DISPATCH_TEST_CI_RECONCILE_INTERVAL", &boot.CIReconcileInterval},
		// kept for one release: decisions-step
		{"DISPATCH_TEST_DECISIONS_STEP_INTERVAL", &boot.DecisionsStepInterval},
		{"DISPATCH_TEST_REDELIVERY_INTERVAL", &boot.RedeliveryInterval},
		{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", &boot.DeliveryReconcileInterval},
		{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", &boot.MaintenanceSweepInterval},
		{"DISPATCH_TEST_HNSW_FREEZE_INTERVAL", &boot.HNSWFreezeInterval},
		{"DISPATCH_TEST_PROCESS_HEARTBEAT", &boot.ProcessHeartbeat},
		{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", &boot.CoverageFillTimeout},
		{"DISPATCH_TEST_COVERAGE_FILL_BACKOFF", &boot.CoverageFillBackoff},
		{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", &boot.CoverageStatementTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", &boot.SearchFillLockTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", &boot.SearchFillReadTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", &boot.SearchFillStandbyRetry},
		{"DISPATCH_TEST_SEARCH_INDEX_RETRY", &boot.SearchIndexRetry},
		{"DISPATCH_TEST_INDEX_BUILD_RETRY", &boot.IndexBuildRetry},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE", &boot.IndexBuildOverdue},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", &boot.IndexBuildOverdueEvery},
		{"DISPATCH_TEST_HTTP_DRAIN", &boot.HTTPDrain},
		{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", &boot.ShutdownProbe},
		{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", &boot.SearchFillReleaseTimeout},
		{"DISPATCH_TEST_RATE_READING_BEFORE_RESET", &boot.RateReadingBeforeReset},
		{"DISPATCH_TEST_OIDC_DISCOVERY_RETRY", &boot.OIDCDiscoveryRetry},
		{"DISPATCH_TEST_POOL_IDLE", &boot.PoolIdle},
	} {
		if err := testHookDuration(env, setting.name, boot.TestHooksEnabled, setting.target); err != nil {
			return bootConfig{}, err
		}
	}
	if boot.HNSWFreezeInterval > time.Hour {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_INTERVAL=%q (expected at most 1h)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_INTERVAL")))
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")); raw != "" {
		if !boot.TestHooksEnabled {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 || strings.TrimLeft(raw, "0123456789") != "" {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD=%q (expected a positive int64 age)", raw)
		}
		boot.HNSWFreezeThreshold = value
	}
	if err := testHookDeadline(env, "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.CIReconcilePassDeadline); err != nil {
		return bootConfig{}, err
	}
	if err := testHookDeadline(env, "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", boot.TestHooksEnabled, &boot.IntakeTakeDeadline); err != nil {
		return bootConfig{}, err
	}
	if err := testHookDeadline(env, "DISPATCH_TEST_ROOM_QUERY_DEADLINE", boot.TestHooksEnabled, &boot.RoomQueryDeadline); err != nil {
		return bootConfig{}, err
	}
	if err := testHookDeadline(env, "DISPATCH_TEST_ENVOY_CALL_DEADLINE", boot.TestHooksEnabled, &boot.EnvoyCallDeadline); err != nil {
		return bootConfig{}, err
	}
	if boot.CoverageFillBackoff > embedqueue.CoverageFirstBackoff {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_COVERAGE_FILL_BACKOFF=%q (expected at most %s, a deployment's first retry bound: a test shortens the wait after a failed fill, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_COVERAGE_FILL_BACKOFF")), embedqueue.CoverageFirstBackoff)
	}
	if err := testHookCount(env, "DISPATCH_TEST_COVERAGE_FILL_FAILURES", boot.TestHooksEnabled, &boot.CoverageFillFailures); err != nil {
		return bootConfig{}, err
	}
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
	if boot.SearchIndexRetry > api.SearchIndexBuildRetry {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_INDEX_RETRY=%q (expected at most %s, a deployment's retry of the background search index build: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_INDEX_RETRY")), api.SearchIndexBuildRetry)
	}
	if err := testHookBool(env, "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", boot.TestHooksEnabled, &boot.SearchIndexBackground); err != nil {
		return bootConfig{}, err
	}
	var largeTableBytes int
	if err := testHookCount(env, "DISPATCH_TEST_LARGE_TABLE_BYTES", boot.TestHooksEnabled, &largeTableBytes); err != nil {
		return bootConfig{}, err
	}
	boot.LargeTableBytes = int64(largeTableBytes)
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_MIGRATIONS")); raw != "" {
		if !boot.TestHooksEnabled {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_MIGRATIONS")
		}
		info, err := os.Stat(raw)
		if err == nil && !info.IsDir() {
			err = errors.New("not a directory")
		}
		if err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_MIGRATIONS=%q (expected a directory of migrations): %w", raw, err)
		}
		boot.ExtraMigrations = raw
	}
	if err := testHookBool(env, "DISPATCH_TEST_INDEX_BUILD_JOB_OFF", boot.TestHooksEnabled, &boot.IndexBuildJobOff); err != nil {
		return bootConfig{}, err
	}
	for _, bound := range []struct {
		name        string
		value, most time.Duration
		what        string
	}{
		{"DISPATCH_TEST_INDEX_BUILD_RETRY", boot.IndexBuildRetry, api.OwedIndexBuildRetry, "a deployment's pause between two rounds of the owed index build"},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE", boot.IndexBuildOverdue, api.IndexBuildOverdueAfter, "the age past which a deployment's overdue check reports an owed index"},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", boot.IndexBuildOverdueEvery, api.IndexBuildOverdueEvery, "a deployment's interval between two reads of the overdue check"},
	} {
		if bound.value > bound.most {
			return bootConfig{}, fmt.Errorf("%s=%q (expected at most %s, %s: a test shortens it, never lengthens it)",
				bound.name, strings.TrimSpace(env.get(bound.name)), bound.most, bound.what)
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_NO_LONGER_OWED_INDEXES")); raw != "" {
		if !boot.TestHooksEnabled {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_NO_LONGER_OWED_INDEXES")
		}
		for value := range strings.SplitSeq(raw, ",") {
			entry := strings.TrimSpace(value)
			if schema, index, ok := strings.Cut(entry, "."); !ok || schema == "" || index == "" {
				return bootConfig{}, fmt.Errorf("DISPATCH_TEST_NO_LONGER_OWED_INDEXES: entry %q (expected an index's schema and name joined by a dot, such as public.my_index)", entry)
			}
			boot.NoLongerOwedIndexes = append(boot.NoLongerOwedIndexes, entry)
		}
	}
	if boot.HTTPDrain > httpDrainBeforeDocuments {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HTTP_DRAIN=%q (expected at most %s, a deployment's drain: what the %s stop grace leaves after the document service's %s budget and a 5s reserve)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HTTP_DRAIN")), httpDrainBeforeDocuments, stopGrace, documentShutdownTimeout)
	}
	if boot.DefineBound > api.DefineBound {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_DEFINE_BOUND=%q (expected at most %s, a deployment's bound on one Define: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DEFINE_BOUND")), api.DefineBound)
	}
	if boot.ShutdownProbe > store.HealthProbeTimeout {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected at most %s, a deployment's probe: the store's own bound on a health probe, which bounds every probe whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT")), store.HealthProbeTimeout)
	}
	if boot.SearchFillReleaseTimeout > textversions.MaxReleaseTimeout {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected at most %s, a deployment's release: the keyword fill's hold renewal interval, which bounds every release whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT")), textversions.MaxReleaseTimeout)
	}
	if boot.RateReadingBeforeReset > githubrate.LastMinute {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_RATE_READING_BEFORE_RESET=%q (expected at most %s, the last-minute reading window)",
			strings.TrimSpace(env.get("DISPATCH_TEST_RATE_READING_BEFORE_RESET")), githubrate.LastMinute)
	}
	if boot.OIDCDiscoveryRetry > oidcDiscoveryRetryBound {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_OIDC_DISCOVERY_RETRY")), oidcDiscoveryRetryBound)
	}
	budget, err := testHookPoolBudget(env, boot.TestHooksEnabled)
	if err != nil {
		return bootConfig{}, err
	}
	boot.PoolBudget = budget
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_GOING_FROZEN_SEARCH")); raw != "" {
		if !boot.TestHooksEnabled {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_GOING_FROZEN_SEARCH")
		}
		if boot.GoingFrozenSearch, err = api.LoadGoingFrozenSearch(raw); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH=%q: %w", raw, err)
		}
	}
	return boot, nil
}

// oidcDiscoveryRetryBound is the most DISPATCH_TEST_OIDC_DISCOVERY_RETRY may set: oidc's first
// background wait after a failed discovery (1 s), the shorter of the two waits the setting
// replaces, so a test shortens both and lengthens neither.
const oidcDiscoveryRetryBound = time.Second

// testHookDuration reads the test-only duration setting name into target, leaving target as it
// is when the setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1, and so
// is any value that is not a positive Go duration.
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

// testHookURL reads the test-only URL setting name into target, leaving target as it is when the
// setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1, and so is any value
// that is not an absolute http or https URL with a host and no query or fragment: a test process
// reaches its stand-ins over plain HTTP, which only the hooks allow. A value that can carry a
// credential is refused by the setting alone (credentialURLRefusal), and the shape refusal names
// the value through redact.URL, as a model group's endpoint is named (resolveModelGroup).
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

// testHookBool reads the test-only yes/no setting name into target, leaving target as it is when
// the setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1; set, only "1"
// turns the hook on, so a value meant as a yes in another spelling leaves it off rather than
// quietly changing the server a test reads.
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

// testHookCount reads the test-only count setting name into target, leaving target as it is when
// the setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1, and so is any
// value positiveSetting refuses.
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

// testHookPoolBudget reads DISPATCH_TEST_POOL_BUDGET, how many connections a test process may open
// to Postgres in all, which its pools scale to (store.WithPoolBudget); zero when it is unset,
// which keeps production's sizes. Like every test-only setting it is refused without
// DISPATCH_TEST_HOOKS=1, and so is a value that is not a whole number of at least
// store.MinBudget.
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
