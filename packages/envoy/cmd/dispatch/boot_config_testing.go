package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/redact"
)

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
		{"DISPATCH_TEST_CI_RECONCILE_INTERVAL", &boot.CIReconcileInterval},
		// kept for one release: decisions-step
		{"DISPATCH_TEST_DECISIONS_STEP_INTERVAL", &boot.DecisionsStepInterval},
		{"DISPATCH_TEST_REDELIVERY_INTERVAL", &boot.RedeliveryInterval},
		{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", &boot.DeliveryReconcileInterval},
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
	problems.invalid("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", boot.TestHooksEnabled, &boot.CIReconcilePassDeadline))
	problems.invalid("DISPATCH_TEST_INTAKE_TAKE_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", boot.TestHooksEnabled, &boot.IntakeTakeDeadline))
	problems.invalid("DISPATCH_TEST_DELIVERY_SHORT_HOLDS", testHookBool(env, "DISPATCH_TEST_DELIVERY_SHORT_HOLDS", boot.TestHooksEnabled, &boot.DeliveryShortHolds))
	problems.invalid("DISPATCH_TEST_ROOM_QUERY_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ROOM_QUERY_DEADLINE", boot.TestHooksEnabled, &boot.RoomQueryDeadline))
	problems.invalid("DISPATCH_TEST_ENVOY_CALL_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ENVOY_CALL_DEADLINE", boot.TestHooksEnabled, &boot.EnvoyCallDeadline))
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
	// Beside a refused lock timeout the statement timeout is the least any fix of it gives, the
	// floor's: a read timeout no longer than that is refused whatever the lock timeout is fixed to.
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
	if boot.OIDCDiscoveryRetry > oidcDiscoveryRetryBound {
		problems.invalid("DISPATCH_TEST_OIDC_DISCOVERY_RETRY", fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_OIDC_DISCOVERY_RETRY")), oidcDiscoveryRetryBound))
	}
	budget, err := testHookPoolBudget(env, boot.TestHooksEnabled)
	problems.invalid("DISPATCH_TEST_POOL_BUDGET", err)
	boot.PoolBudget = budget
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

// indexUpkeepTestSettings reads the index upkeep's test hooks into boot: its fixed gauge's file
// (DISPATCH_TEST_DATABASE_GAUGE_FILE, which collectBootFeatures makes boot.DatabaseGauge), its
// cadence, a rebuild's lock wait and an option change's, each a duration a test shortens and never
// lengthens, its near-limit age, the indexes it treats as retired beside the server's own list, and
// whether it only stamps the tables its setting names and makes no pass. Each is refused without
// DISPATCH_TEST_HOOKS=1, and each refusal is a problem of its setting.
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

// retiredIndexEntries is DISPATCH_TEST_INDEX_UPKEEP_RETIRED's entries, raw split at its commas: each
// a <schema>.<index> as the catalog spells it. An entry of any other shape is the setting's
// problem, and then it names none.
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
