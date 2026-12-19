package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// collectorLine is one line the collector logged, as listener-retirement-reader.sh reads it.
type collectorLine struct {
	Msg     string `json:"msg"`
	At      int64  `json:"at"`
	Metrics string `json:"metrics"`
}

// collectorLines reads every collector line of output, in the order they were logged.
func collectorLines(t *testing.T, output string) []collectorLine {
	t.Helper()
	var lines []collectorLine
	for text := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		var line collectorLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("the collector logged %q, which is no JSON line: %v", text, err)
		}
		if line.Msg == legacySubjectsLogLine {
			lines = append(lines, line)
		}
	}
	return lines
}

// The retirement reader reads a listener's routes and relay sockets from the collector's lines, so
// the first line a process logs already carries the route counter and the relay-socket gauge, with
// the values they hold then, beside the gate's two metrics, and no metric the collector does not
// log.
func TestTheCollectorLogsTheRetirementFamiliesFromItsFirstLine(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	met.NewCounter(legacySubjectsMetric, "old-form names").Inc([2]string{"kind", "interest"})
	met.NewGaugeFunc(startTimeMetric, "the process start", func() int64 { return 1797000000 })
	newListenerRequests(met).Inc([2]string{"credential", credentialBroker}, [2]string{"path", sendRoute})
	newRelaySocketsGauge(met).Set(2)
	met.NewCounter("envoy_messages_received_total", "a metric the collector does not log").Inc()
	logs := &cmdtest.LockedBuffer{}

	startLegacySubjectsLog(logging.NewWithWriter("collector", logs), met, time.Hour)()

	lines := collectorLines(t, logs.String())
	if len(lines) == 0 {
		t.Fatalf("the collector logged no %q line:\n%s", legacySubjectsLogLine, logs.String())
	}
	first := lines[0].Metrics
	for _, want := range []string{
		`envoy_listener_legacy_subjects_total{kind="interest"} 1`,
		"envoy_listener_start_time_seconds 1797000000",
		`envoy_listener_requests_total{credential="broker",path="/v1/messages/send"} 1`,
		"envoy_listener_relay_sockets 2",
	} {
		if !strings.Contains(first, want+"\n") {
			t.Errorf("the first line's metrics carry no %q:\n%s", want, first)
		}
	}
	if strings.Contains(first, "envoy_messages_received_total") {
		t.Errorf("the first line's metrics carry a metric the collector does not log:\n%s", first)
	}
}

// A process's end is covered by the collector's last line: the stop logs one more line of the same
// message and attributes, with what the metrics hold at the stop, and one more attribute, final
// (true), which no minute line carries, so a reader tells the stop's line from a minute line by it
// rather than by when it came. The stop returns only once the line is written, so nothing that
// exits after the stop loses it. A second stop logs nothing more.
func TestTheCollectorWritesALastLineWhenItStops(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	requests := newListenerRequests(met)
	sockets := newRelaySocketsGauge(met)
	logs := &cmdtest.LockedBuffer{}
	stop := startLegacySubjectsLog(logging.NewWithWriter("collector", logs), met, time.Hour)
	testwait.Eventually(t, "the collector's first line", func() bool { return strings.Contains(logs.String(), legacySubjectsLogLine) })

	requests.Inc([2]string{"credential", credentialBroker}, [2]string{"path", relaySocketPattern})
	sockets.Set(1)
	stop()
	stop()

	lines := collectorLines(t, logs.String())
	if len(lines) != 2 {
		t.Fatalf("the collector logged %d lines, want its first and its last:\n%s", len(lines), logs.String())
	}
	var fields []map[string]any
	for i, text := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var got map[string]any
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatalf("line %d is no JSON: %v", i, err)
		}
		for _, varies := range []string{"time", "ts", "at", "metrics"} {
			delete(got, varies)
		}
		fields = append(fields, got)
	}
	if final, ok := fields[0]["final"]; ok {
		t.Fatalf("the first line, a minute line, carries final %v", final)
	}
	if final := fields[1]["final"]; final != true {
		t.Fatalf("the last line's final is %v, want true", final)
	}
	delete(fields[1], "final")
	if !maps.Equal(fields[0], fields[1]) {
		t.Fatalf("the last line's fields %v differ from the first's %v but for final", fields[1], fields[0])
	}
	last := lines[1]
	if !strings.Contains(last.Metrics, `envoy_listener_requests_total{credential="broker",path="/v1/sessions/{session}/relay"} 1`+"\n") ||
		!strings.Contains(last.Metrics, "envoy_listener_relay_sockets 1\n") {
		t.Fatalf("the last line does not carry the request and the socket counted before the stop:\n%s", last.Metrics)
	}
	if last.At < lines[0].At {
		t.Fatalf("the last line's at %d comes before the first's %d", last.At, lines[0].At)
	}
}

// recordedWrites keeps each line a logger writes, with whether the server's one request had
// ended when it was written.
type recordedWrites struct {
	mu       sync.Mutex
	finished *atomic.Bool
	lines    []string
	ended    []bool
	written  chan struct{}
}

func (w *recordedWrites) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, string(p))
	w.ended = append(w.ended, w.finished.Load())
	select {
	case w.written <- struct{}{}:
	default:
	}
	return len(p), nil
}

// The stop ends the collector after the HTTP server has stopped and its last request has ended,
// so the last line counts every request the process admitted: a request still in its handler when
// the stop begins has ended before the last line is written.
func TestTheStopWritesTheCollectorsLastLineAfterTheServerStops(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		finished.Store(true)
	})}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		if response, err := http.Get("http://" + listener.Addr().String()); err == nil {
			_ = response.Body.Close()
		}
	}()
	testwait.Receive(t, "the request to reach its handler", entered)

	writes := &recordedWrites{finished: &finished, written: make(chan struct{}, 1)}
	stopCollector := startLegacySubjectsLog(logging.NewWithWriter("collector", writes), metrics.New(), time.Hour)
	testwait.Receive(t, "the collector's first line", writes.written)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		parts := listenerParts{server: server, client: client, lane: roleLane{forwards: newRoleForwarder(listenerDeliveryHandlerConfig{})}}
		stopListener(logging.NewWithWriter("listener", &cmdtest.LockedBuffer{}), parts, listenerLoops{collector: stopCollector})
	}()
	if err := testwait.Receive(t, "the server to stop accepting", served); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("the server ended with %v, want %v", err, http.ErrServerClosed)
	}
	close(release)
	testwait.Receive(t, "the stop to return", stopped)
	testwait.Receive(t, "the request's answer", answered)

	writes.mu.Lock()
	defer writes.mu.Unlock()
	if len(writes.lines) != 2 {
		t.Fatalf("the collector wrote %d lines, want its first and its last:\n%s", len(writes.lines), strings.Join(writes.lines, ""))
	}
	if !writes.ended[1] {
		t.Fatal("the collector's last line was written while the server still held a request in its handler")
	}
}
