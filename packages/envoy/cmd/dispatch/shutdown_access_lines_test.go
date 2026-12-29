package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type gatedWriter struct {
	gate   chan struct{}
	opened sync.Once
	log    *logtest.Buffer
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	<-w.gate
	return w.log.Write(p)
}

func (w *gatedWriter) open() { w.opened.Do(func() { close(w.gate) }) }

// The stop's last step closes the access writer and waits for the lines queued when it began, so a
// stop writes every one of them. Stderr here takes nothing until the access writer has been closed
// (a probe line offered to it is dropped once it is), so the lines are all still queued when the
// last step begins; a stop that did not wait for the writer would return before the test opens
// stderr, and one that abandoned the queued lines would lose them.
func TestTheShutdownWritesEveryQueuedAccessLine(t *testing.T) {
	t.Parallel()
	const queued = 20
	database := storetest.Open(t)
	registry := metrics.New()
	log := &logtest.Buffer{}
	stderr := &gatedWriter{gate: make(chan struct{}), log: log}
	lines := accesslog.NewLines(stderr, registry, accessLineCap, accessByteCap)
	t.Cleanup(func() {
		stderr.open()
		lines.Close(accessDrainBound)
	})
	for n := range queued {
		_, _ = fmt.Fprintf(lines.Writer(accesslog.RequestLine), "{\"time\":\"2026-12-04T09:00:00Z\",\"severity\":\"INFO\",\"message\":%q,\"n\":%d}\n", accesslog.Message, n)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	served := make(chan error, 1)
	go func() {
		server := &http.Server{Handler: http.NotFoundHandler()}
		_, err := serveUntilStopped(ctx, cancel, startServing(t.Context(), cancel, server, listener), nil, func(time.Time) {}, shutdownPlan{
			server: server, documents: documentService, pool: database.Pool, stopAdmission: func() {},
			running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0), lines: lines,
		})
		served <- err
	}()
	cancel()
	dropped := accesslog.LinesMetric + `{kind="request",outcome="` + accesslog.LineDropped + `"}`
	abandoned := accesslog.LinesMetric + `{kind="request",outcome="` + accesslog.LineAbandoned + `"}`
	testwait.Until(t, "the stop's last step to close the access writer", func() (string, bool) {
		if len(served) > 0 {
			t.Fatalf("serveUntilStopped returned before it closed the access writer, with the queued lines unwritten")
		}
		_, _ = lines.Writer(accesslog.RequestLine).Write([]byte("{\"message\":\"probe\"}\n"))
		text := string(registry.Text(accesslog.LinesMetric))
		return text, metricSample(t, text, dropped) > 0
	})
	stderr.open()
	if err := testwait.Receive(t, "the stop", served); err != nil {
		t.Fatalf("serveUntilStopped: %v", err)
	}

	var accessLines []float64
	for _, line := range logtest.JSONLines(t, log.String()) {
		if line["message"] == accesslog.Message {
			n, _ := line["n"].(float64)
			accessLines = append(accessLines, n)
		}
	}
	if len(accessLines) != queued {
		t.Fatalf("%d access lines were written, want the %d queued when the stop began; the log:\n%s", len(accessLines), queued, log)
	}
	for want, got := range accessLines {
		if float64(want) != got {
			t.Fatalf("the access lines were written in the order %v, want 0 to %d", accessLines, queued-1)
		}
	}
	if text := string(registry.Text(accesslog.LinesMetric)); metricSample(t, text, abandoned) != 0 {
		t.Fatalf("the stop abandoned access lines that stderr took:\n%s", text)
	}
}
