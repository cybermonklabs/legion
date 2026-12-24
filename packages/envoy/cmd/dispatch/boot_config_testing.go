package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	boot = collectBootHNSWFreezeTestSettings(env, boot, problems)
	boot = collectBootDeliveryTestSettings(env, boot, problems)
	boot = collectBootChecksTestSettings(env, boot, problems)
	problems.invalid("DISPATCH_TEST_INTAKE_TAKE_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", boot.TestHooksEnabled, &boot.IntakeTakeDeadline))
	boot = collectBootDeliveryIntakeHolds(env, boot, problems)
	boot = collectBootDocsTestSettings(env, boot, problems)
	problems.invalid("DISPATCH_TEST_ENVOY_CALL_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ENVOY_CALL_DEADLINE", boot.TestHooksEnabled, &boot.EnvoyCallDeadline))
	boot = collectBootEmbedqueueTestSettings(env, boot, problems)
	problems.invalid("DISPATCH_TEST_DELIVERY_COMMIT", testHookDeliveryCommit(env, boot.TestHooksEnabled, &boot.DeliveryCommit))
	boot = collectBootTextversionsTestSettings(env, boot, problems)
	boot = collectBootSearchTestSettings(env, boot, problems)
	problems.invalid(blockIndexWakeSetting, testHookBool(env, blockIndexWakeSetting, boot.TestHooksEnabled, &boot.BlockIndexTestWake))
	problems.invalid(cursorFillBatchSetting, testHookCount(env, cursorFillBatchSetting, boot.TestHooksEnabled, &boot.CursorFillBatchSize))
	if boot.HTTPDrain > httpDrainBeforeDocuments {
		problems.invalid("DISPATCH_TEST_HTTP_DRAIN", fmt.Errorf("DISPATCH_TEST_HTTP_DRAIN=%q (expected at most %s, a deployment's drain: what the %s stop grace leaves after the document service's %s budget and a 5s reserve)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HTTP_DRAIN")), httpDrainBeforeDocuments, stopGrace, documentShutdownTimeout))
	}
	boot = collectBootAPITestSettings(env, boot, problems)
	if boot.ShutdownProbe > store.HealthProbeTimeout {
		problems.invalid("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected at most %s, a deployment's probe: the store's own bound on a health probe, which bounds every probe whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT")), store.HealthProbeTimeout))
	}
	boot = collectBootTextversionsReleaseTimeout(env, boot, problems)
	boot = collectBootGitHubTestSettings(env, boot, problems)
	boot = collectBootIdentityTestSettings(env, boot, problems)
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
	boot = collectBootGoingTestSettings(env, boot, problems)
	return boot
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

const (
	deliveryCommitHold     = "hold"
	deliveryCommitRollback = "rollback"
)

const deliveryHoldMessage = "test hold: delivery write held before commit"

func testHookDeliveryCommit(env settingValues, testHooksEnabled bool, target *string) error {
	const name = "DISPATCH_TEST_DELIVERY_COMMIT"
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	if raw != deliveryCommitHold && raw != deliveryCommitRollback {
		return fmt.Errorf("%s=%q (expected %s, %s or unset)", name, raw, deliveryCommitHold, deliveryCommitRollback)
	}
	*target = raw
	return nil
}

func beforeDeliveryCommit(mode string) func(context.Context, string, string) error {
	switch mode {
	case deliveryCommitHold:
		return func(ctx context.Context, postKind, postID string) error {
			slog.Info(deliveryHoldMessage, "post_kind", postKind, "post_id", postID)
			<-ctx.Done()
			return ctx.Err()
		}
	case deliveryCommitRollback:
		return func(_ context.Context, postKind, postID string) error {
			return fmt.Errorf("DISPATCH_TEST_DELIVERY_COMMIT=%s: the %s write of %s rolls back",
				deliveryCommitRollback, postKind, postID)
		}
	default:
		return nil
	}
}
