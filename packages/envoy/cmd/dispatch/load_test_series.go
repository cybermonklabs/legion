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

// loadTestSeriesPrefix is the prefix of every series a load test reads this server by: its judge
// scrapes each process's series of that prefix and takes their deltas over a measured window
// (packages/envoy/loadtest's envoyMetricsPrefix), the series of
// docs/site/src/content/docs/dispatch/server/load-test-series.md among them. The final lines write
// every series of it the process registers, so a process that ends inside a measured window
// counts each to its end, whichever of them the judge reads.
const loadTestSeriesPrefix = "envoy_dispatch_"

// plantedIssueKey is an issue key as Dispatch spells one (text's issueKeyPattern).
var plantedIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$`)

// testRouteHooks reads DISPATCH_TEST_ROUTE_DELAY and DISPATCH_TEST_PLANT_ITEM, each
// `<METHOD> <pattern>=<value>` (api.ParseTestRouteHook), into problems under each name: each is
// refused without DISPATCH_TEST_HOOKS=1 and for a value that is not a positive Go duration or an
// issue key. It reads their syntax alone: a hook on a route the API table does not mount is refused
// where the server registers its routes (api.Register), before it serves. Reading the table here
// would reach every handler from resolveBootConfig, which the copy lock's order guard (api's
// TestCopyLockComesBeforeEveryPendingRowAndEvent) would then read as an event append ahead of the
// parent status repair, which takes the copy lock (api.RunParentStatusRepairAtBoot).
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

// finalStampWait is how long the final lines wait for the stamps the process's last frames and
// publishes still need, before each one still waiting is observed in the top bucket.
const finalStampWait = 2 * time.Second

// finalMetricsMessage is the prefix of each final line: one line of the exposition text of the
// series of loadTestSeriesPrefix follows it. finalMetricsEnd is the line after the last.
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

// writeFinalMetrics writes every series of loadTestSeriesPrefix to logger once the shutdown is
// over, so a process that ends inside a load test's measured window still counts to its end: it
// waits up to finalStampWait for the stamps its waiting deliveries need, gives up on each one still
// waiting (events.LiveDelivery.GiveUpWaiting), then writes one finalMetricsMessage line per line of
// the series' exposition text and the finalMetricsEnd line, with the count of lines and complete,
// the shutdown's answer: false when the database stopped answering or the outbox missed its stop
// budget.
func writeFinalMetrics(logger *slog.Logger, delivery *events.LiveDelivery, registry *metrics.Registry, complete bool) {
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

// commitStampsApplication is the application_name of the connection the process's commit stamps
// are sent on (commitStampSender), which pg_stat_activity shows.
const commitStampsApplication = "dispatch commit stamps"

// commitStampSender sends the process's commit stamps (store.NotifyCommits) for
// events.LiveDelivery.SendCommits, outside any request, on a connection of its own
// (store.Pool.Dedicated, one of the listener connections store.ConnectionsPerProcess counts),
// dialed at its first send and again after a send that failed. The shutdown's close of the pools
// does not close it, so the stamps of commits answered during the drain still reach every other
// process after the close, until main closes the sender once its final lines are written.
// SendCommits calls send from one goroutine, so it takes no lock.
type commitStampSender struct {
	pool *store.Pool
	conn *pgx.Conn
}

// send sends payloads on the sender's connection, dialing it first where it holds none, and
// closes the connection on a failure, so the retry dials a new one.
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

// close closes the sender's connection, bounded, so a connection gone half-open cannot hold the
// stop in its Terminate.
func (s *commitStampSender) close() {
	if s.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.conn.Close(ctx)
	s.conn = nil
}

// commitStampListener is the process's stamp listener: a LISTEN on store.CommitsChannel, on a
// connection of its own from pool's listener connections, whose every notification delivery
// hears (events.LiveDelivery.Heard). main runs it from its start until its final metrics lines,
// past the shutdown's wait for the live sockets, so a frame written then still finds its stamp.
// Once its first LISTEN is answered it reads the newest committed event (hearFrom), so a delivery
// of an event committed before then, whose stamp it could not hear, is timed from the event's
// created_at rather than observed in +Inf as unstamped.
func commitStampListener(delivery *events.LiveDelivery, pool *store.Pool) *pglisten.Listener {
	return &pglisten.Listener{Owner: "dispatch", Dial: pool.Listener, Channels: []string{store.CommitsChannel}, OnNotify: delivery.Heard,
		OnConnected: func() { hearFrom(delivery, pool) }}
}

// hearFromTimeout bounds the stamp listener's read of the newest committed event.
const hearFromTimeout = 5 * time.Second

// hearFrom reads on pool the newest event committed once the stamp listener listened
// (events.LiveDelivery.HearFrom); a read that fails is logged, and the next connection's reads
// again, deliveries meanwhile counting as unstamped.
func hearFrom(delivery *events.LiveDelivery, pool *store.Pool) {
	ctx, cancel := context.WithTimeout(context.Background(), hearFromTimeout)
	defer cancel()
	if err := delivery.HearFrom(ctx, pool); err != nil {
		slog.Warn("dispatch: live delivery could not read the newest event once its stamp listener listened", "error", err)
	}
}
