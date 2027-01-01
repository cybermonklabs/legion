package main

import (
	"cmp"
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

const (
	requestsInFlight = "requests in flight"
	editsNotStored   = "document edits not stored yet"
)

type stopProgress struct {
	clock        clock.Clock
	registration *processes.Registration

	mu       sync.Mutex
	waitsFor func() (name string, began time.Time)
	late     clock.Timer
}

func (p *stopProgress) begin(name string) {
	began := p.clock.Now()
	p.follow(func() (string, time.Time) { return name, began })
}

func (p *stopProgress) follow(waitsFor func() (name string, began time.Time)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waitsFor = waitsFor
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
	waitsFor := p.waitsFor
	p.mu.Unlock()
	name, began := waitsFor()
	var inUse []string
	for _, stats := range collectPoolStats(pool, p.registration) {
		if n := stats.Stat.AcquiredConns(); n > 0 && stats.Name != store.HealthPoolName {
			inUse = append(inUse, fmt.Sprintf("%s=%d", stats.Name, n))
		}
	}
	slog.Warn("dispatch: the stop still waits after its exit deadline", "waits_for", name, "waited", p.clock.Now().Sub(began).String(),
		"connections_in_use", strings.Join(inUse, " "), "deadline", exitDeadline)
}

func (j *shutdownJoins) waitsFor(documents *docs.Service, pool *store.Pool) (name string, began time.Time) {
	open := stillOpen(j.drained, documents, pool)
	if step := j.step.Load(); step != nil && !j.passed.Load() {
		return strings.Join(append([]string{step.name}, open...), ", "), step.began
	}
	return cmp.Or(strings.Join(open, ", "), "the next look at requests, document edits and connections"), j.began
}

func stillOpen(drained <-chan struct{}, documents *docs.Service, pool *store.Pool) []string {
	var open []string
	if !isClosed(drained) {
		open = append(open, requestsInFlight)
	}
	if documents.StoringEdits() {
		open = append(open, editsNotStored)
	}
	if pool.Use().InUse > 0 {
		open = append(open, "connections in use")
	}
	return open
}
