package main

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const stopReportAfter = time.Second

const (
	lastWaitAfterExit = shutdownExitReserve - logExitMargin - 250*time.Millisecond
	lastWaitLeast     = 50 * time.Millisecond
)

const requestsInFlight = "requests in flight"

type stopProgress struct {
	clock        clock.Clock
	registration *processes.Registration

	mu       sync.Mutex
	waitsFor func() (name string, began time.Time)
	late     clock.Timer
	lastWait time.Time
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

func (p *stopProgress) drain(name string, bounded func()) {
	p.begin(name)
	bounded()
}

func (p *stopProgress) wait(name string, wait func()) {
	p.begin(name)
	p.mu.Lock()
	by := p.lastWait
	p.mu.Unlock()
	if by.IsZero() {
		wait()
		return
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		wait()
	}()
	if least := p.clock.Now().Add(lastWaitLeast); by.Before(least) {
		by = least
	}
	if !closedBy(p.clock, ended, by) {
		slog.Warn("dispatch: exit before the kill with a step still held", "waits_for", name)
	}
}

func (p *stopProgress) reportPast(exitDeadline time.Time, pool *store.Pool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastWait = exitDeadline.Add(lastWaitAfterExit)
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

func (j *shutdownJoins) waitsFor(pool *store.Pool) (name string, began time.Time) {
	open := stillOpen(j.drained, pool)
	if step := j.step.Load(); step != nil && !j.passed.Load() {
		return strings.Join(append([]string{step.name}, open...), ", "), step.began
	}
	return cmp.Or(strings.Join(open, ", "), "the next look at requests and connections"), j.began
}

type heldSteps struct {
	mu    sync.Mutex
	names []string
}

func (h *heldSteps) end(name string, end func()) {
	if end == nil {
		return
	}
	h.mu.Lock()
	h.names = append(h.names, name)
	h.mu.Unlock()
	end()
	h.mu.Lock()
	defer h.mu.Unlock()
	at := slices.Index(h.names, name)
	h.names = slices.Delete(h.names, at, at+1)
}

func (h *heldSteps) await(name string, ended <-chan struct{}) {
	if ended != nil {
		h.end(name, func() { <-ended })
	}
}

func (h *heldSteps) waiting() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.names) == 0 {
		return []string{natsExit}
	}
	return slices.Sorted(slices.Values(h.names))
}

func stillOpen(drained <-chan struct{}, pool *store.Pool) []string {
	var open []string
	if !isClosed(drained) {
		open = append(open, requestsInFlight)
	}
	if pool.Use().InUse > 0 {
		open = append(open, "connections in use")
	}
	return open
}
