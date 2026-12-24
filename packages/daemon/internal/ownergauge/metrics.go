package ownergauge

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const Address = ":9464"

const (
	resumeLoop = "resume"
	timerLoop  = "timer"
)

var active atomic.Pointer[Gauges]

// Gauges is a single daemon's view of completed owner passes.
type Gauges struct {
	escapedOwner, escapedDeployment string
	mu                              sync.Mutex
	resume, timer                   time.Time
	outbox                          time.Time
	overdue                         float64
	ageReadFailures                 uint64
}

func New(actors bool, project, deployment string) *Gauges {
	if !actors {
		return nil
	}
	return &Gauges{escapedOwner: labelEscaper.Replace("legion-" + project), escapedDeployment: labelEscaper.Replace(deployment)}
}

// Serve makes g the process's owner metrics until the returned function closes the listener.
func (g *Gauges) Serve(listener net.Listener, log *slog.Logger) func() {
	active.Store(g)
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Error("owner metrics listener stopped", "error", err)
		}
	}()
	return func() {
		active.CompareAndSwap(g, nil)
		_ = srv.Close()
		<-done
	}
}

// Ran records a completed pass of the resume or timer loop.
func Ran(loop string) {
	g := active.Load()
	if g == nil {
		return
	}
	var lastRun *time.Time
	switch loop {
	case resumeLoop:
		lastRun = &g.resume
	case timerLoop:
		lastRun = &g.timer
	default:
		return
	}
	at := time.Now()
	g.mu.Lock()
	*lastRun = at
	g.mu.Unlock()
}

// OutboxRan publishes both gauges from the same successful outbox sweep.
func (g *Gauges) OutboxRan(at time.Time, seconds float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.outbox, g.overdue = at, seconds
}

// OutboxAgeReadFailed records a failed overdue read without changing either gauge.
func (g *Gauges) OutboxAgeReadFailed() {
	g.mu.Lock()
	g.ageReadFailures++
	g.mu.Unlock()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func (g *Gauges) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g == nil || r.URL.Path != "/metrics" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	g.mu.Lock()
	resume, timer, outbox, overdue := g.resume, g.timer, g.outbox, g.overdue
	ageReadFailures := g.ageReadFailures
	g.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintln(w, "# TYPE owner_loop_last_run_timestamp_seconds gauge")
	for _, loop := range [...]struct {
		name string
		at   time.Time
	}{{resumeLoop, resume}, {timerLoop, timer}, {"outbox", outbox}} {
		if !loop.at.IsZero() {
			_, _ = fmt.Fprintf(w, "owner_loop_last_run_timestamp_seconds{owner=\"%s\",loop=\"%s\",deployment=\"%s\"} %d\n", g.escapedOwner, loop.name, g.escapedDeployment, loop.at.Unix())
		}
	}
	_, _ = fmt.Fprintln(w, "# TYPE owner_outbox_oldest_overdue_seconds gauge")
	if !outbox.IsZero() {
		_, _ = fmt.Fprintf(w, "owner_outbox_oldest_overdue_seconds{owner=\"%s\",deployment=\"%s\"} %g\n", g.escapedOwner, g.escapedDeployment, overdue)
	}
	_, _ = fmt.Fprintln(w, "# TYPE legion_outbox_overdue_age_read_failures_total counter")
	_, _ = fmt.Fprintf(w, "legion_outbox_overdue_age_read_failures_total{owner=\"%s\",deployment=\"%s\"} %d\n",
		g.escapedOwner, g.escapedDeployment, ageReadFailures)
}
