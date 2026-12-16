package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/streamsink"
)

// metricsAddrEnv names the address the store serves its metrics on, in Prometheus text at any
// path; unset is defaultMetricsAddr, every address of the host or pod.
const (
	metricsAddrEnv     = "EVENTSTORE_METRICS_ADDR"
	defaultMetricsAddr = ":13390"
)

// storeMetrics are what the store's alerts read:
//
//   - event_store_lag_messages: the messages the store's consumer has not had acknowledged, as the
//     last reconcile pass read them. While no ClickHouse replica takes the store's inserts, the
//     store pauses and this rises.
//   - event_store_lag_seconds: how long ago the stream stored the oldest message the store may
//     lack, computed at each scrape, so it rises between passes too; 0 when the lag is no message,
//     and missing before the first pass or when that time could not be read.
//   - event_store_lag_reported_timestamp_seconds: when the last pass reported the lag; a store
//     whose passes stopped is seen by its age.
//   - event_store_lost_sequences, by reason: at the last complete loss reading (lossread.go), the
//     sequences of the ranges found missing at least the window ago that the store does not hold
//     and an operator has not waived. Every reason is reported after the first complete reading,
//     and nothing before it. A reading that fails changes nothing: the value stays the last
//     complete one, and its time below says how old it is. The page reads this with that time.
//   - event_store_loss_reading_timestamp_milliseconds: when that reading completed, in Unix
//     milliseconds, so ties between two processes are rare and a reader that stopped is seen by
//     its age. Both are rendered from one reading per scrape (handler).
//   - event_store_history_setting_refused: 1 while the last pass refused EVENTSTORE_HISTORY_BEFORE
//     because it names another stream incarnation (a stream restored since the declaration), so
//     no missing range is history; 0 otherwise. Missing before the first pass.
type storeMetrics struct {
	registry *metrics.Registry
	messages atomic.Uint64
	oldest   atomic.Int64 // Unix nanoseconds, 0 for none
	reported atomic.Int64 // Unix seconds, 0 before the first report
	refused  atomic.Int64 // 1 refused, 0 not, -1 before the first pass
	// reading is the last complete loss reading, nil before one. publishLoss replaces it under
	// readingMu's write lock and handler renders a scrape under its read lock, so the gauges of
	// one scrape all come from one reading.
	reading   atomic.Pointer[lossReading]
	readingMu sync.RWMutex
}

func newStoreMetrics() *storeMetrics {
	m := &storeMetrics{registry: metrics.New()}
	m.refused.Store(-1)
	m.registry.NewOptionalGaugeFunc("event_store_lag_messages",
		"Messages of the stream the event store's consumer has not had acknowledged, at the last reconcile pass.",
		func() (int64, bool) { return int64(m.messages.Load()), m.reported.Load() != 0 })
	m.registry.NewOptionalGaugeFunc("event_store_lag_seconds",
		"Seconds since the stream stored the oldest message the event store may lack; 0 with no message lacking.",
		func() (int64, bool) {
			if m.reported.Load() == 0 {
				return 0, false
			}
			if m.messages.Load() == 0 {
				return 0, true
			}
			oldest := m.oldest.Load()
			if oldest == 0 {
				return 0, false
			}
			return int64(time.Since(time.Unix(0, oldest)).Seconds()), true
		})
	m.registry.NewOptionalGaugeFunc("event_store_lag_reported_timestamp_seconds",
		"Unix time of the event store's last report of its lag.",
		func() (int64, bool) { return m.reported.Load(), m.reported.Load() != 0 })
	m.registry.NewGaugeSetFunc("event_store_lost_sequences",
		"Stream sequences found missing at least the window ago that the event store does not hold and an operator has not waived, by reason, at its last complete loss reading.",
		func() []metrics.GaugeSample {
			r := m.reading.Load()
			if r == nil {
				return nil
			}
			samples := make([]metrics.GaugeSample, 0, len(lostReasons))
			for _, reason := range lostReasons {
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"reason", string(reason)}}, Value: int64(r.lost[reason])})
			}
			return samples
		})
	m.registry.NewOptionalGaugeFunc("event_store_loss_reading_timestamp_milliseconds",
		"Unix time in milliseconds when the event store completed the loss reading event_store_lost_sequences reports.",
		func() (int64, bool) {
			r := m.reading.Load()
			if r == nil {
				return 0, false
			}
			return r.at.UnixMilli(), true
		})
	m.registry.NewOptionalGaugeFunc("event_store_history_setting_refused",
		"1 while the event store refuses its EVENTSTORE_HISTORY_BEFORE, which names another stream incarnation; 0 otherwise.",
		func() (int64, bool) { v := m.refused.Load(); return v, v >= 0 })
	return m
}

// publishLoss makes r the reading the loss gauges report, between two scrapes, never within one.
func (m *storeMetrics) publishLoss(r lossReading) {
	m.readingMu.Lock()
	defer m.readingMu.Unlock()
	m.reading.Store(&r)
}

// handler renders one scrape from one loss reading: publishLoss waits for the scrape to finish.
func (m *storeMetrics) handler() http.Handler {
	inner := m.registry.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		m.readingMu.RLock()
		defer m.readingMu.RUnlock()
		inner.ServeHTTP(w, req)
	})
}

// reportHistoryRefused is the store's streamsink.Config.ReportHistoryRefused.
func (m *storeMetrics) reportHistoryRefused(refused bool) {
	if refused {
		m.refused.Store(1)
		return
	}
	m.refused.Store(0)
}

// reportLag is the store's streamsink.Config.ReportLag.
func (m *storeMetrics) reportLag(l streamsink.Lag) {
	m.messages.Store(l.Messages)
	oldest := int64(0)
	if !l.Oldest.IsZero() {
		oldest = l.Oldest.UnixNano()
	}
	m.oldest.Store(oldest)
	m.reported.Store(time.Now().Unix())
}

// serve serves the metrics on the address metricsAddrEnv names until ctx ends.
func (m *storeMetrics) serve(ctx context.Context, log *slog.Logger) error {
	addr := os.Getenv(metricsAddrEnv)
	if addr == "" {
		addr = defaultMetricsAddr
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: m.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("event store: metrics server stopped", "error", err)
		}
	}()
	log.Info("event store: metrics served", "addr", listener.Addr().String())
	return nil
}
