package main

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const stopReportAfter = time.Second

type stopProgress struct {
	clock        clock.Clock
	registration *processes.Registration

	mu    sync.Mutex
	name  func() string
	began time.Time
	late  clock.Timer
}

func (p *stopProgress) begin(name string) { p.beginNamed(func() string { return name }) }

func (p *stopProgress) beginNamed(name func() string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.name, p.began = name, p.clock.Now()
}

func (p *stopProgress) wait(name string, wait func()) {
	p.begin(name)
	wait()
}

func (p *stopProgress) reportPast(exitDeadline time.Time, pool *store.Pool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.late = p.clock.AfterFunc(exitDeadline.Add(stopReportAfter).Sub(p.clock.Now()), func() { p.report(exitDeadline, pool) })
}

func (p *stopProgress) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.late != nil {
		p.late.Stop()
	}
}

func (p *stopProgress) report(exitDeadline time.Time, pool *store.Pool) {
	p.mu.Lock()
	name, began := p.name, p.began
	p.mu.Unlock()
	var inUse []string
	for _, stats := range collectPoolStats(pool, p.registration) {
		if n := stats.Stat.AcquiredConns(); n > 0 && stats.Name != store.HealthPoolName {
			inUse = append(inUse, fmt.Sprintf("%s=%d", stats.Name, n))
		}
	}
	slog.Warn("dispatch: the stop still waits after its exit deadline", "waits_for", name(), "waited", p.clock.Now().Sub(began).String(),
		"connections_in_use", strings.Join(inUse, " "), "deadline", exitDeadline)
}

func stillOpen(drained <-chan struct{}, documentService *docs.Service, pool *store.Pool) string {
	var open []string
	select {
	case <-drained:
	default:
		open = append(open, "requests in flight")
	}
	if documentService.StoringEdits() {
		open = append(open, "document edits not stored yet")
	}
	if pool.Use().InUse > 0 {
		open = append(open, "connections in use")
	}
	if len(open) == 0 {
		return "the next look at requests, document edits and connections"
	}
	return strings.Join(open, ", ")
}
