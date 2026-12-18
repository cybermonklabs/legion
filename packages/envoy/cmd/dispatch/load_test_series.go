package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// The five series a load test judges this server by (cmd/dispatch/README.md, "The load test's
// series"), in the order its final lines write them.
var loadTestSeries = []string{
	accesslog.RequestDurationMetric,
	accesslog.PrioritiesRequestDurationMetric,
	store.PoolAcquireMetric,
	outbox.OldestUnsentMetric,
	events.LiveDeliveryMetric,
}

// plantedIssueKey is an issue key as Dispatch spells one (text's issueKeyPattern).
var plantedIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)

// testRouteHooks reads DISPATCH_TEST_ROUTE_DELAY and DISPATCH_TEST_PLANT_ITEM, each
// `<METHOD> <pattern>=<value>` (api.ParseTestRouteHook): each is refused without
// DISPATCH_TEST_HOOKS=1 and for a value that is not a positive Go duration or an issue key. It reads
// their syntax alone: a hook on a route the API table does not mount is refused where the server
// registers its routes (api.Register), before it serves. Reading the table here would reach every
// handler from resolveBootConfig, which the copy lock's order guard (api's
// TestCopyLockComesBeforeEveryPendingRowAndEvent) would then read as an event append ahead of
// main's boot fix, which takes the copy lock (api.RunParentStatusFixAtBoot).
func testRouteHooks(env settingValues, testHooksEnabled bool) (api.TestRouteHooks, error) {
	var hooks api.TestRouteHooks
	read := func(name string) (route, value string, set bool, err error) {
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return "", "", false, nil
		}
		if !testHooksEnabled {
			return "", "", true, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
		}
		route, value, err = api.ParseTestRouteHook(raw)
		if err != nil {
			return "", "", true, fmt.Errorf("%s: %w", name, err)
		}
		return route, value, true, nil
	}
	route, value, set, err := read("DISPATCH_TEST_ROUTE_DELAY")
	if err != nil {
		return api.TestRouteHooks{}, err
	}
	if set {
		delay, err := time.ParseDuration(value)
		if err != nil || delay <= 0 {
			return api.TestRouteHooks{}, fmt.Errorf("DISPATCH_TEST_ROUTE_DELAY: %q is not a positive Go duration", value)
		}
		hooks.DelayRoute, hooks.Delay = route, delay
	}
	route, value, set, err = read("DISPATCH_TEST_PLANT_ITEM")
	if err != nil {
		return api.TestRouteHooks{}, err
	}
	if set {
		if !plantedIssueKey.MatchString(value) {
			return api.TestRouteHooks{}, fmt.Errorf("DISPATCH_TEST_PLANT_ITEM: %q is not an issue key", value)
		}
		hooks.PlantRoute, hooks.PlantIssue = route, value
	}
	return hooks, nil
}

// finalMetricsLog reads DISPATCH_FINAL_METRICS_LOG: `1` writes the final lines, unset none, and
// any other value refuses the start, so a spelling meant as a yes is never read as a no.
func finalMetricsLog(env settingValues) (bool, error) {
	switch raw := strings.TrimSpace(env.get("DISPATCH_FINAL_METRICS_LOG")); raw {
	case "":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("DISPATCH_FINAL_METRICS_LOG=%q (expected 1 or unset)", raw)
	}
}

// mountedMethods are the methods the router mounts a route under (api.DeclaredRoutes), with HEAD
// beside GET, which net/http serves on every GET pattern: every other method is the request
// series' accesslog.OtherMethod.
func mountedMethods() []string {
	var methods []string
	for _, route := range api.DeclaredRoutes() {
		if route.Method != "" && !slices.Contains(methods, route.Method) {
			methods = append(methods, route.Method)
		}
	}
	if slices.Contains(methods, http.MethodGet) && !slices.Contains(methods, http.MethodHead) {
		methods = append(methods, http.MethodHead)
	}
	slices.Sort(methods)
	return methods
}

// finalStampWait is how long the final lines wait for the stamps the process's last frames and
// publishes still need, before each one still waiting is observed in the top bucket.
const finalStampWait = 2 * time.Second

// finalMetricsMessage is the prefix of each final line: one line of the five series' exposition
// text follows it. finalMetricsEnd is the line after the last.
const (
	finalMetricsMessage = "dispatch: final metrics "
	finalMetricsEnd     = "dispatch: final metrics end"
)

// finalMetricsStep is the last step of the shutdown under DISPATCH_FINAL_METRICS_LOG=1
// (writeFinalMetrics on delivery and registry, to logger), nil when the setting is off.
func finalMetricsStep(on bool, delivery *events.LiveDelivery, registry *metrics.Registry, logger *slog.Logger) func(complete bool) {
	if !on {
		return nil
	}
	return func(complete bool) { writeFinalMetrics(logger, delivery, registry, complete) }
}

// writeFinalMetrics writes the five series to logger once the shutdown is over, so a process that
// ends inside a load test's measured window still counts to its end: it waits up to
// finalStampWait for the stamps its waiting deliveries need, observes each one still waiting in
// the top bucket (events.LiveDelivery.GiveUpWaiting), then writes one finalMetricsMessage line per
// line of the series' exposition text and the finalMetricsEnd line, with the count of lines and
// complete, the shutdown's answer: false when the database stopped answering or the outbox
// missed its stop budget.
func writeFinalMetrics(logger *slog.Logger, delivery *events.LiveDelivery, registry *metrics.Registry, complete bool) {
	delivery.AwaitStamps(finalStampWait)
	delivery.GiveUpWaiting()
	lines := 0
	for line := range strings.SplitSeq(string(registry.Text(loadTestSeries...)), "\n") {
		if line == "" {
			continue
		}
		logger.Info(finalMetricsMessage + line)
		lines++
	}
	logger.Info(finalMetricsEnd, "lines", lines, "complete", complete)
}

// sendCommitStamps is the closure the process's commit stamps are sent in (store.NotifyCommits),
// which events.LiveDelivery.SendCommits runs on the shared pool, outside any request.
func sendCommitStamps(pool *store.Pool) func(ctx context.Context, payloads []string) error {
	return func(ctx context.Context, payloads []string) error {
		return store.NotifyCommits(ctx, pool, payloads)
	}
}

// commitStampListener is the process's stamp listener: a LISTEN on store.CommitsChannel, on a
// connection of its own from pool's listener connections, whose every notification delivery
// hears (events.LiveDelivery.Heard). main runs it from its start until its final metrics lines,
// past the shutdown's wait for the live sockets, so a frame written then still finds its stamp.
func commitStampListener(delivery *events.LiveDelivery, pool *store.Pool) *pglisten.Listener {
	return &pglisten.Listener{Owner: "dispatch", Dial: pool.Listener, Channels: []string{store.CommitsChannel}, OnNotify: delivery.Heard}
}
