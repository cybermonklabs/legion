package main

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// Include every Dispatch series so a process that stops between scrapes still contributes its final values.
const loadTestSeriesPrefix = "envoy_dispatch_"

var plantedIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)

// Reading the route table during boot would place its handlers' event appends before the
// parent-status repair in the copy-lock order guard.
func testRouteHooks(env settingValues, testHooksEnabled bool, problems *settingProblems) api.TestRouteHooks {
	var hooks api.TestRouteHooks
	read := func(name string) (route, value string, ok bool) {
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return "", "", false
		}
		if !testHooksEnabled {
			problems.invalid(name, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name))
			return "", "", false
		}
		route, value, err := api.ParseTestRouteHook(raw)
		if err != nil {
			problems.invalid(name, fmt.Errorf("%s: %w", name, err))
			return "", "", false
		}
		return route, value, true
	}
	if route, value, ok := read("DISPATCH_TEST_ROUTE_DELAY"); ok {
		if delay, err := time.ParseDuration(value); err != nil || delay <= 0 {
			problems.invalid("DISPATCH_TEST_ROUTE_DELAY", fmt.Errorf("DISPATCH_TEST_ROUTE_DELAY: %q is not a positive Go duration", value))
		} else {
			hooks.DelayRoute, hooks.Delay = route, delay
		}
	}
	if route, value, ok := read("DISPATCH_TEST_PLANT_ITEM"); ok {
		if !plantedIssueKey.MatchString(value) {
			problems.invalid("DISPATCH_TEST_PLANT_ITEM", fmt.Errorf("DISPATCH_TEST_PLANT_ITEM: %q is not an issue key", value))
		} else {
			hooks.PlantRoute, hooks.PlantIssue = route, value
		}
	}
	return hooks
}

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

const finalStampWait = 2 * time.Second

const (
	finalMetricsMessage = "dispatch: final metrics "
	finalMetricsEnd     = "dispatch: final metrics end"
)

func finalMetricsStep(on bool, delivery *events.LiveDelivery, registry *metrics.Registry, logger *slog.Logger) func(complete bool) {
	if !on {
		return nil
	}
	return func(complete bool) { writeFinalMetrics(logger, delivery, registry, complete) }
}

func writeFinalMetrics(logger *slog.Logger, delivery *events.LiveDelivery, registry *metrics.Registry, complete bool) {
	// Stamps from another process may still be in transit after local deliveries stop.
	delivery.AwaitStamps(finalStampWait)
	delivery.GiveUpWaiting()
	lines := 0
	for line := range strings.SplitSeq(string(registry.TextWithPrefix(loadTestSeriesPrefix)), "\n") {
		if line == "" {
			continue
		}
		logger.Info(finalMetricsMessage + line)
		lines++
	}
	logger.Info(finalMetricsEnd, "lines", lines, "complete", complete)
}

const commitStampsApplication = "dispatch commit stamps"

// A dedicated connection survives pool shutdown, so commits during the drain can still be stamped.
// SendCommits owns the sender from one goroutine.
type commitStampSender struct {
	pool *store.Pool
	conn *pgx.Conn
}

func (s *commitStampSender) send(ctx context.Context, payloads []string) error {
	if s.conn == nil {
		conn, err := s.pool.Dedicated(ctx, commitStampsApplication)
		if err != nil {
			return fmt.Errorf("dial the commit stamps' connection: %w", err)
		}
		s.conn = conn
	}
	if err := store.NotifyCommits(ctx, s.conn, payloads); err != nil {
		s.close()
		return err
	}
	return nil
}

func (s *commitStampSender) close() {
	if s.conn == nil {
		return
	}
	// Bound Terminate so a half-open connection cannot hold process exit.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.conn.Close(ctx)
	s.conn = nil
}

// This listener outlives the process context so frames written during drain can still receive stamps.
// Reading the newest event on connection also dates deliveries whose stamps predate the LISTEN.
func commitStampListener(delivery *events.LiveDelivery, pool *store.Pool) *pglisten.Listener {
	return &pglisten.Listener{Owner: "dispatch", Dial: pool.Listener, Channels: []string{store.CommitsChannel}, OnNotify: delivery.Heard,
		OnConnected: func() { hearFrom(delivery, pool) }}
}

const hearFromTimeout = 5 * time.Second

func hearFrom(delivery *events.LiveDelivery, pool *store.Pool) {
	ctx, cancel := context.WithTimeout(context.Background(), hearFromTimeout)
	defer cancel()
	if err := delivery.HearFrom(ctx, pool); err != nil {
		slog.Warn("dispatch: live delivery could not read the newest event once its stamp listener listened", "error", err)
	}
}
