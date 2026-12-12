package main

import (
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The metrics the one-minute collector logs of every listener.
// packages/envoy/scripts/legacy-subjects-gate.sh reads the first two: the count of names callers
// gave in their old form, and when this process started, so that two readings of the count are
// known to be one process's. packages/envoy/scripts/listener-retirement-reader.sh reads all four:
// the route each admitted /v1 request reached and the relay sockets open, which no reader outside
// Dispatch's pods can get from /metrics.
const (
	legacySubjectsMetric   = "envoy_listener_legacy_subjects_total"
	startTimeMetric        = "envoy_listener_start_time_seconds"
	listenerRequestsMetric = "envoy_listener_requests_total"
	relaySocketsMetric     = "envoy_listener_relay_sockets"
)

// legacySubjectsLogMetrics is what each collector line carries, as /metrics serves it.
var legacySubjectsLogMetrics = []string{legacySubjectsMetric, startTimeMetric, listenerRequestsMetric, relaySocketsMetric}

// legacySubjectsLogLine is the message of the log line that carries those metrics, the line
// the gate and the retirement reader find in a listener pod's log.
const legacySubjectsLogLine = "listener legacy subjects"

// legacySubjectsLogInterval is how often the listener logs that line.
const legacySubjectsLogInterval = time.Minute

// startLegacySubjectsLog logs legacySubjectsLogLine at once and every interval: the text /metrics
// serves for legacySubjectsLogMetrics (metrics.Registry.Text, attribute metrics), and the Unix
// second it was read at (attribute at). The stop it returns logs one last line of the same message
// and attributes and one more, final (true), and returns once that line is written, so a reader of
// the log holds each process to the end it was stopped at rather than to its last minute, and
// tells that line from a minute line by the attribute rather than by when it came. The readers
// read a listener in a cluster from these lines of its pod's log rather than from its /metrics,
// because the operator who runs them may read a pod's log in each listener's namespace
// (Dispatch's listener included) and may not reach its /metrics: the pod proxy is refused there,
// and the listener's NetworkPolicy admits its port from Dispatch's own pods alone.
func startLegacySubjectsLog(logger *logging.Logger, met *metrics.Registry, interval time.Duration) (stop func()) {
	stopping := make(chan struct{})
	done := make(chan struct{})
	logLine := func(final ...slog.Attr) {
		logger.Info(legacySubjectsLogLine, append([]slog.Attr{
			slog.Int64("at", time.Now().Unix()),
			slog.String("metrics", string(met.Text(legacySubjectsLogMetrics...))),
		}, final...)...)
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			logLine()
			select {
			case <-stopping:
				logLine(slog.Bool("final", true))
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(stopping) })
		<-done
	}
}
