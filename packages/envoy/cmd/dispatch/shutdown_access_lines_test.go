package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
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

// gatedWriter is a stderr whose every Write waits for open, and then writes to the log the test
// reads, which the final metrics lines are written to as well, so the log holds the order the two
// were written in.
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

// The stop's last step writes every access line queued when it began before it writes the first
// final metrics line: serveUntilStopped closes the access writer, which drains what stderr takes,
// and only then runs the final step. Stderr here takes nothing until the access writer has been
// closed (a probe line offered to it is dropped once it is), so the lines are all still queued
// when the last step begins; a step that ran the final lines without waiting for the writer would
// return before the test opens stderr, and one that abandoned the queued lines would lose them.
func TestTheShutdownWritesEveryAccessLineBeforeTheFinalMetrics(t *testing.T) {
	t.Parallel()
	const queued = 20
	database := storetest.Open(t)
	registry := metrics.New()
	// The request series is registered, as main's observer registers it, so the final lines hold
	// at least its HELP and TYPE lines.
	accesslog.NewObserver(registry, nil)
	log := &logtest.Buffer{}
	stderr := &gatedWriter{gate: make(chan struct{}), log: log}
	lines := accesslog.NewLines(stderr, registry, accessLineCap, accessByteCap)
	t.Cleanup(func() {
		stderr.open()
		lines.Close(accessDrainBound)
	})
	for n := range queued {
		_, _ = fmt.Fprintf(lines, "{\"time\":\"2026-12-04T09:00:00Z\",\"severity\":\"INFO\",\"message\":%q,\"n\":%d}\n", accesslog.Message, n)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	final := finalMetricsStep(true, nil, registry, slog.New(slog.NewJSONHandler(log, nil)))
	served := make(chan error, 1)
	go func() {
		_, err := serveUntilStopped(ctx, cancel, &http.Server{Handler: http.NotFoundHandler()}, listener, documentService, database.Pool,
			func(time.Time) {}, func() {}, func() {}, func() {}, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0), lines, final)
		served <- err
	}()
	cancel()
	// Each outcome is served from the writer's start at 0, so the reads take its value.
	dropped := accesslog.LinesMetric + `{outcome="` + accesslog.LineDropped + `"}`
	abandoned := accesslog.LinesMetric + `{outcome="` + accesslog.LineAbandoned + `"}`
	testwait.Until(t, "the stop's last step to close the access writer", func() (string, bool) {
		if len(served) > 0 {
			t.Fatalf("serveUntilStopped returned before it closed the access writer, with the queued lines unwritten")
		}
		_, _ = lines.Write([]byte("{\"message\":\"probe\"}\n"))
		text := string(registry.Text(accesslog.LinesMetric))
		return text, seriesCount(t, text, dropped) > 0
	})
	stderr.open()
	if err := testwait.Receive(t, "the stop and its final lines", served); err != nil {
		t.Fatalf("serveUntilStopped: %v", err)
	}

	written := logtest.JSONLines(t, log.String())
	var accessLines []float64
	lastAccess, firstFinal := -1, -1
	for index, line := range written {
		message, _ := line["message"].(string)
		stopMessage, _ := line["msg"].(string)
		switch {
		case message == accesslog.Message:
			n, _ := line["n"].(float64)
			accessLines = append(accessLines, n)
			lastAccess = index
		case strings.HasPrefix(stopMessage, finalMetricsMessage) || stopMessage == finalMetricsEnd:
			if firstFinal < 0 {
				firstFinal = index
			}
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
	if firstFinal < 0 || firstFinal < lastAccess {
		t.Fatalf("the first final metrics line is entry %d of the log and the last access line entry %d, want every access line first; the log:\n%s", firstFinal, lastAccess, log)
	}
	if text := string(registry.Text(accesslog.LinesMetric)); seriesCount(t, text, abandoned) != 0 {
		t.Fatalf("the stop abandoned access lines that stderr took:\n%s", text)
	}
}
