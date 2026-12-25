//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	readyzTimeout        = time.Second
	readinessPollPeriod  = 2 * time.Second
	readinessPollTimeout = 2 * time.Second
)

type readyzResponse struct {
	Ready   bool     `json:"ready"`
	Missing []string `json:"missing"`
}

func writeReadyz(w http.ResponseWriter, missing []string) {
	if len(missing) == 0 {
		api.WriteJSON(w, http.StatusOK, readyzResponse{Ready: true, Missing: []string{}})
		return
	}
	api.WriteJSON(w, http.StatusServiceUnavailable, readyzResponse{Missing: missing})
}

func readyzHandler(database *store.Store, release *readiness.Build, outbox outboxStatus) http.HandlerFunc {
	var prerequisitesDone atomic.Bool
	prerequisitesDone.Store(release == nil)
	return func(w http.ResponseWriter, r *http.Request) {
		if database == nil {
			writeReadyz(w, []string{"database"})
			return
		}
		if !prerequisitesDone.Load() {
			ctx, cancel := context.WithTimeout(r.Context(), readyzTimeout)
			report, err := readiness.Check(ctx, database.Pool, *release)
			cancel()
			switch {
			case err != nil:
				writeReadyz(w, []string{"database"})
			case !report.Ready():
				writeReadyz(w, report.Missing)
			default:
				prerequisitesDone.Store(true)
				writeReadyz(w, outboxMissing(outbox))
			}
			return
		}
		if database.Pool.PingHealthWithin(r.Context(), readyzTimeout) != nil {
			writeReadyz(w, []string{"database"})
			return
		}
		writeReadyz(w, outboxMissing(outbox))
	}
}

func outboxMissing(outbox outboxStatus) []string {
	if ready, _ := probeOutbox(outbox); !ready {
		return []string{"outbox_inbox"}
	}
	return nil
}

type outboxStatus interface {
	Status() bus.ReplyPathStatus
}

type outboxBody struct {
	OutboxNATS    *bool   `json:"outbox_nats"`
	OutboxInbox   *string `json:"outbox_inbox"`
	OutboxRefused *string `json:"outbox_inbox_refused"`
}

func probeOutbox(outbox outboxStatus) (bool, outboxBody) {
	if outbox == nil {
		return outboxProbe(nil)
	}
	status := outbox.Status()
	return outboxProbe(&status)
}

func outboxProbe(status *bus.ReplyPathStatus) (ready bool, body outboxBody) {
	if status == nil {
		return true, body
	}
	up, inbox := status.Up, replyPathStateName(status.State)
	body.OutboxNATS, body.OutboxInbox = &up, &inbox
	if refused, ok := status.Settled.(bus.RefusedOutcome); ok {
		body.OutboxRefused = &refused.Reason
	}
	return status.Ready(), body
}

func replyPathStateName(state bus.ReplyPathState) string {
	switch state {
	case bus.ReplyPending:
		return "pending"
	case bus.ReplyConfirmed:
		return "confirmed"
	case bus.ReplyRefused:
		return "refused"
	}
	return "not_subscribed"
}

type readinessPhase uint8

const (
	readinessWaitingForPrerequisites readinessPhase = iota
	readinessWaitingForRegistration
	readinessWaitingForFinalRead
)

type readinessGate struct {
	starting http.Handler
	served   atomic.Pointer[http.Handler]

	mu            sync.Mutex
	report        readiness.Report
	readFailed    bool
	phase         readinessPhase
	assetsMissing bool
	assetsEpoch   uint64

	prerequisites     chan struct{}
	registeredHandler chan http.Handler
	pollDone          chan struct{}
}

func newReadinessGate(metrics http.Handler) *readinessGate {
	g := &readinessGate{
		readFailed: true, prerequisites: make(chan struct{}),
		registeredHandler: make(chan http.Handler), pollDone: make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", livez)
	mux.HandleFunc("GET /readyz", g.startingReadyz)
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("/", routes.RefuseWhileStarting)
	g.starting = refuseContentSniffing(mux)
	return g
}

func (g *readinessGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if next := g.served.Load(); next != nil {
		(*next).ServeHTTP(w, r)
		return
	}
	g.starting.ServeHTTP(w, r)
}

func livez(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func (g *readinessGate) startingReadyz(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	if next := g.served.Load(); next != nil {
		g.mu.Unlock()
		(*next).ServeHTTP(w, r)
		return
	}
	var missing []string
	switch g.phase {
	case readinessWaitingForPrerequisites:
		missing = slices.Clip(g.report.Missing)
	case readinessWaitingForRegistration:
		missing = append(missing, "registry")
	case readinessWaitingForFinalRead:
		if !g.assetsMissing && !g.readFailed {
			missing = append(missing, "registry")
		}
	}
	if g.phase != readinessWaitingForPrerequisites && g.assetsMissing {
		missing = append(missing, "assets")
	}
	if g.readFailed {
		missing = append(missing, "database")
	}
	g.mu.Unlock()
	writeReadyz(w, missing)
}

func (g *readinessGate) noteMissingAssets() {
	g.mu.Lock()
	g.assetsMissing = true
	g.assetsEpoch++
	g.mu.Unlock()
}

func (g *readinessGate) noteFailedRead() {
	g.mu.Lock()
	g.readFailed = true
	g.mu.Unlock()
}

func (g *readinessGate) openAfterRegistration(ctx context.Context, handler http.Handler) bool {
	select {
	case g.registeredHandler <- handler:
	case <-ctx.Done():
		return false
	}
	<-g.pollDone
	return g.served.Load() != nil
}

func (g *readinessGate) poll(ctx context.Context, pool *store.Pool, build readiness.Build) {
	defer close(g.pollDone)
	ticker := time.NewTicker(readinessPollPeriod)
	defer ticker.Stop()
	var handler http.Handler
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, readinessPollTimeout)
		var report readiness.Report
		var available bool
		var err error
		var assetsEpoch uint64
		if g.phase != readinessWaitingForPrerequisites {
			g.mu.Lock()
			assetsEpoch = g.assetsEpoch
			g.mu.Unlock()
			available, err = readiness.CheckAssets(readCtx, pool, build.DashboardBuild, build.DashboardAssets)
			if err == nil && build.DashboardBuild == "" {
				err = pool.PingHealthWithin(readCtx, readinessPollTimeout)
			}
		} else {
			report, err = readiness.Check(readCtx, pool, build)
		}
		cancel()
		if ctx.Err() != nil {
			return
		}

		g.mu.Lock()
		g.readFailed = err != nil
		if err == nil {
			if g.phase != readinessWaitingForPrerequisites {
				if assetsEpoch == g.assetsEpoch {
					g.assetsMissing = !available
				}
			} else {
				g.report = report
				if report.Ready() {
					g.phase = readinessWaitingForRegistration
					close(g.prerequisites)
				}
			}
		}
		if handler != nil && err == nil && !g.assetsMissing {
			g.served.Store(&handler)
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case handler = <-g.registeredHandler:
			g.mu.Lock()
			g.phase = readinessWaitingForFinalRead
			g.mu.Unlock()
		}
	}
}

func openStepDatabase(ctx context.Context, boot bootConfig) *store.Store {
	opened := make(chan *store.Store)
	go func() {
		for ctx.Err() == nil {
			database, err := openServerStore(ctx, boot)
			if err == nil {
				select {
				case opened <- database:
				case <-ctx.Done():
					database.Pool.Close()
				}
				return
			}
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: open database; retrying", "error", err)
			timer := time.NewTimer(readinessPollPeriod)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			}
		}
	}()
	select {
	case database := <-opened:
		return database
	case <-ctx.Done():
		return nil
	}
}
