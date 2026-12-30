package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
)

const loadTestSeriesPrefix = "envoy_dispatch_"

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
	delivery.AwaitStamps(finalStampWait)
	delivery.GiveUpWaiting()
	lines := 0
	for line := range strings.SplitSeq(string(loadTestSeriesText(registry)), "\n") {
		if line == "" {
			continue
		}
		logger.Info(finalMetricsMessage + line)
		lines++
	}
	logger.Info(finalMetricsEnd, "lines", lines, "complete", complete)
}

// loadTestSeriesText is the exposition text of every metric whose name starts with
// loadTestSeriesPrefix, exactly as /metrics serves them. Registry.Series also asks the gauge sets and
// gauge groups of other names for their samples. That is safe in the last step of a stop, since each of
// the server's answers from memory: the pools' gauges read a closed pool, and one that still closes,
// without a wait.
func loadTestSeriesText(registry *metrics.Registry) []byte {
	var names []string
	for _, series := range registry.Series() {
		if strings.HasPrefix(series.Name, loadTestSeriesPrefix) && !strings.Contains(series.Name, "_group") {
			names = append(names, series.Name)
		}
	}
	return registry.Text(names...)
}

type commitStampSender struct {
	pool *store.Pool
	conn *pgx.Conn
}

func (s *commitStampSender) send(ctx context.Context, payloads []string) error {
	if s.conn == nil {
		conn, err := s.pool.Dedicated(ctx, store.CommitStampsSenderApplicationName)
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.conn.Close(ctx)
	s.conn = nil
}

func commitStampListener(delivery *events.LiveDelivery, pool *store.Pool) *pglisten.Listener {
	return &pglisten.Listener{Owner: "dispatch", Channels: []string{store.CommitsChannel}, OnNotify: delivery.Heard,
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return pool.Dedicated(ctx, store.CommitStampsListenerApplicationName)
		},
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
