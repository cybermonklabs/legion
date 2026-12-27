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
	outboxLoop = "outbox"
)

var active atomic.Pointer[Gauges]

type Gauges struct {
	escapedOwner, escapedDeployment string
	clock                           func() time.Time
	mu                              sync.Mutex
	resume, timer                   time.Time
	outbox                          outboxSweep
	ageReadFailures                 uint64
}

// No scrape shows the age without the time of the sweep that read it.
type outboxSweep struct {
	ran     bool
	at      time.Time
	overdue float64
}

func New(actors bool, project, deployment string) *Gauges {
	if !actors {
		return nil
	}
	return &Gauges{escapedOwner: labelEscaper.Replace("legion-" + project), escapedDeployment: labelEscaper.Replace(deployment),
		clock: time.Now}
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

func RanResume() {
	if g := active.Load(); g != nil {
		g.ran(&g.resume)
	}
}

func RanTimer() {
	if g := active.Load(); g != nil {
		g.ran(&g.timer)
	}
}

func (g *Gauges) ran(loop *time.Time) {
	at := g.clock()
	g.mu.Lock()
	*loop = at
	g.mu.Unlock()
}

func (g *Gauges) OutboxRan(at time.Time, seconds float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.outbox = outboxSweep{ran: true, at: at, overdue: seconds}
}

// Neither gauge changes on a failed read.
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
	resume, timer, outbox := g.resume, g.timer, g.outbox
	ageReadFailures := g.ageReadFailures
	g.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintln(w, "# TYPE owner_loop_last_run_timestamp_seconds gauge")
	for _, loop := range [...]struct {
		name string
		at   time.Time
	}{{resumeLoop, resume}, {timerLoop, timer}} {
		if !loop.at.IsZero() {
			_, _ = fmt.Fprintf(w, "owner_loop_last_run_timestamp_seconds{owner=\"%s\",loop=\"%s\",deployment=\"%s\"} %d\n", g.escapedOwner, loop.name, g.escapedDeployment, loop.at.Unix())
		}
	}
	if outbox.ran {
		_, _ = fmt.Fprintf(w, "owner_loop_last_run_timestamp_seconds{owner=\"%s\",loop=\"%s\",deployment=\"%s\"} %d\n", g.escapedOwner, outboxLoop, g.escapedDeployment, outbox.at.Unix())
	}
	_, _ = fmt.Fprintln(w, "# TYPE owner_outbox_oldest_overdue_seconds gauge")
	if outbox.ran {
		_, _ = fmt.Fprintf(w, "owner_outbox_oldest_overdue_seconds{owner=\"%s\",deployment=\"%s\"} %g\n", g.escapedOwner, g.escapedDeployment, outbox.overdue)
	}
	_, _ = fmt.Fprintln(w, "# TYPE legion_outbox_overdue_age_read_failures_total counter")
	_, _ = fmt.Fprintf(w, "legion_outbox_overdue_age_read_failures_total{owner=\"%s\",deployment=\"%s\"} %d\n",
		g.escapedOwner, g.escapedDeployment, ageReadFailures)
}
