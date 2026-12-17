// Command alert-runner runs the event store's alert rules: each owner's newest version of the rows
// of events.alert_rules, each rule on its own schedule. A rule is a query, a schedule, a route and
// the sources it reads. For each item a rule's query returns, the runner publishes one Envoy
// message to the rule's route when the item first appears, and one more when the item is still
// returned the repeat interval after that first message; it records each try's answer in
// events.alert_state, and a restart reads that table again, so it sends no message twice.
//
// It reads ClickHouse over the HTTP interface as a login of its own, and publishes through an
// Envoy listener's publish route (/v1/messages/publish) as the Legion daemon publishes its notices
// (packages/daemon/internal/notify): to the role's topic, keeping nothing for a role no live
// session holds, under a dedupe key made of the rule, the item and the firing's number. A message
// the listener did not deliver is sent again with backoff, under the same key, so a send repeated
// after a crash is stored once. REFERENCE.md of internal/dispatch/telemetry says what each column
// of the two tables holds.
//
// Exactly one runner runs at a time: two would each send every message.
//
//	ALERT_RUNNER_CLICKHOUSE_URL            the base URL of ClickHouse's HTTP interface (required)
//	ALERT_RUNNER_CLICKHOUSE_USER           the login it reads and records as (alert_runner)
//	ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE  a file holding that login's password (none)
//	ALERT_RUNNER_ENVOY_URL                 the Envoy listener it publishes through (required)
//	ALERT_RUNNER_ENVOY_TOKEN_FILE          a file holding the bearer it presents there, read again
//	                                       at each send so a rotated token is taken (none)
//	ALERT_RUNNER_REPEAT                    how long after an item's first message its second is
//	                                       sent while the item is still returned (24h)
//	ALERT_RUNNER_RETRY_FIRST               the wait before an undelivered message is sent again,
//	                                       doubled at each try (30s)
//	ALERT_RUNNER_RETRY_MAX                 the longest of those waits (30m)
//	ALERT_RUNNER_RELOAD                    how often it reads the rules again (1m)
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/logging"
)

func main() {
	slog.SetDefault(slog.New(logging.NewCloudHandler(os.Stderr)))
	if err := run(); err != nil {
		slog.Error("alert runner: stopped", "error", err)
		os.Exit(1)
	}
}

// breakForControl names one rule the runner deliberately gets wrong, and is empty in every build
// but the ones a control builds: the k-alerts check builds the runner once with each break
// (-ldflags "-X main.breakForControl=<break>") and requires the assertion that break defeats to
// fail, so no assertion of that check can pass on an instrument that cannot fail. The breaks are
// the brokenX constants; a build that names one logs an ERROR line at its start, so such a build
// serving anywhere says so in its first line.
var breakForControl string

// The breaks a control builds the runner with, each defeating one assertion of k-alerts.
const (
	// brokenNoFirst never sends an item's first message.
	brokenNoFirst = "no-first"
	// brokenNoRepeat never sends the second message of an item still returned.
	brokenNoRepeat = "no-repeat"
	// brokenForgetState reads no row of events.alert_state at its start and publishes under a
	// dedupe key of its own process, so a restart sends again what the runner before it sent,
	// past the listener's dedupe as well as its own record.
	brokenForgetState = "forget-state"
	// brokenNoRetry takes every answer as an end, so a message the listener did not deliver is
	// never sent again.
	brokenNoRetry = "no-retry"
	// brokenSendCleared sends a message for an item its rule no longer returns.
	brokenSendCleared = "send-cleared"
	// brokenAnyColumns loads a rule whose query lacks a column its route reads.
	brokenAnyColumns = "any-columns"
	// brokenAnySource loads a rule that names no source.
	brokenAnySource = "any-source"
	// brokenRouteEmptyRoot sends a tree-architect row whose tree root is empty, to the architect
	// of a tree of its own making, rather than recording no-route.
	brokenRouteEmptyRoot = "route-empty-root"
	// brokenShadowSends sends the items of a rule routed shadow.
	brokenShadowSends = "shadow-sends"
	// brokenUnrecordedRetry records a firing the listener took after a failed try as taken at
	// its first try, with no reason, so the failed try leaves no record.
	brokenUnrecordedRetry = "unrecorded-retry"
	// brokenFixedToArchitect sends a fixed route's items to the architect of their tree, as if
	// the rule were routed tree-architect.
	brokenFixedToArchitect = "fixed-to-architect"
	// brokenAllVersions runs every version of each owner's rules, not the newest alone.
	brokenAllVersions = "all-versions"
	// brokenEmptySends sends a message for a run whose query returned nothing.
	brokenEmptySends = "empty-sends"
)

// controlBreaks are every break a control builds, in the order the k-alerts Jobs run them.
var controlBreaks = []string{brokenNoFirst, brokenNoRepeat, brokenForgetState, brokenNoRetry, brokenSendCleared, brokenAnyColumns,
	brokenAnySource, brokenRouteEmptyRoot, brokenShadowSends, brokenUnrecordedRetry, brokenFixedToArchitect, brokenAllVersions, brokenEmptySends}

// broken reports whether this build is a control's with the break name.
func broken(name string) bool { return breakForControl == name }

func run() error {
	cfg, err := readConfig(os.Getenv)
	if err != nil {
		return err
	}
	if breakForControl != "" {
		slog.Error("alert runner: this build is a control's, built to get one rule deliberately wrong; it must serve nothing", "break", breakForControl)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	runner := newRunner(
		&clickHouseStore{client: telemetry.NewClient(cfg.clickHouseURL, cfg.login)},
		newEnvoyPublisher(cfg.envoyURL, cfg.envoyTokenFile),
		cfg.timing,
	)
	slog.Info("alert runner: starts", "clickhouse", redacted(cfg.clickHouseURL), "user", cfg.login.User, "envoy", redacted(cfg.envoyURL),
		"repeat", cfg.timing.repeat.String(), "retry_first", cfg.timing.retryFirst.String(), "retry_max", cfg.timing.retryMax.String(), "reload", cfg.timing.reload.String())
	runner.run(ctx)
	return nil
}

// redacted is a URL as a log line may name it: with any password it carries replaced.
func redacted(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return "(a URL that does not parse)"
	}
	return parsed.Redacted()
}

// config is the runner's settings, read from its environment (readConfig).
type config struct {
	clickHouseURL  string
	login          telemetry.Login
	envoyURL       string
	envoyTokenFile string
	timing         timing
}

// timing is how long the runner waits for what: the repeat interval, the backoff of a send the
// listener did not deliver, and how often it reads the rules again.
type timing struct {
	repeat     time.Duration
	retryFirst time.Duration
	retryMax   time.Duration
	reload     time.Duration
}

// defaultTiming is the runner's timing where its environment names none.
var defaultTiming = timing{repeat: 24 * time.Hour, retryFirst: 30 * time.Second, retryMax: 30 * time.Minute, reload: time.Minute}

// readConfig reads the settings the command's doc comment lists from getenv, refusing a value it
// cannot use rather than running with another.
func readConfig(getenv func(string) string) (config, error) {
	cfg := config{
		clickHouseURL:  getenv("ALERT_RUNNER_CLICKHOUSE_URL"),
		login:          telemetry.Login{User: cmp.Or(getenv("ALERT_RUNNER_CLICKHOUSE_USER"), "alert_runner")},
		envoyURL:       strings.TrimRight(getenv("ALERT_RUNNER_ENVOY_URL"), "/"),
		envoyTokenFile: getenv("ALERT_RUNNER_ENVOY_TOKEN_FILE"),
		timing:         defaultTiming,
	}
	for name, value := range map[string]string{"ALERT_RUNNER_CLICKHOUSE_URL": cfg.clickHouseURL, "ALERT_RUNNER_ENVOY_URL": cfg.envoyURL} {
		if err := absoluteHTTP(value); err != nil {
			return config{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	if file := getenv("ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE"); file != "" {
		password, err := os.ReadFile(file)
		if err != nil {
			return config{}, fmt.Errorf("ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE: %w", err)
		}
		cfg.login.Password = strings.TrimSpace(string(password))
	}
	for _, setting := range []struct {
		name  string
		value *time.Duration
	}{
		{"ALERT_RUNNER_REPEAT", &cfg.timing.repeat},
		{"ALERT_RUNNER_RETRY_FIRST", &cfg.timing.retryFirst},
		{"ALERT_RUNNER_RETRY_MAX", &cfg.timing.retryMax},
		{"ALERT_RUNNER_RELOAD", &cfg.timing.reload},
	} {
		text := getenv(setting.name)
		if text == "" {
			continue
		}
		parsed, err := time.ParseDuration(text)
		if err != nil || parsed <= 0 {
			return config{}, fmt.Errorf("%s must be a positive Go duration such as 30s or 24h, got %q", setting.name, text)
		}
		*setting.value = parsed
	}
	if cfg.timing.retryMax < cfg.timing.retryFirst {
		return config{}, fmt.Errorf("ALERT_RUNNER_RETRY_MAX (%s) is shorter than ALERT_RUNNER_RETRY_FIRST (%s)", cfg.timing.retryMax, cfg.timing.retryFirst)
	}
	return cfg, nil
}

// absoluteHTTP refuses a value that is not an absolute http or https URL with a host.
func absoluteHTTP(value string) error {
	if value == "" {
		return errors.New("is required")
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("must be an absolute http or https URL")
	}
	return nil
}
