package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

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

// readyzHandler answers /readyz once a process serves. A step-on process's readiness gate read
// every release prerequisite before it opened, so its only read is a bounded round trip on the
// health pool (health), even after an outage. A step-off process (release is its readiness build)
// serves before it builds the optional indexes (store.MigrateDeferredIndexes), so until one read
// finds every prerequisite of its build done it reads them as the gate does, within readyzTimeout;
// after that it only pings. A failed optional build stays pending, so such a process answers
// 503 naming it until `envoy-dispatch migrate` or a restart builds it. No history fill is a
// prerequisite: a process answers ready with one owed (readiness.Check lists none).
func readyzHandler(database *store.Store, health *store.HealthProbe, release *readiness.Build) http.HandlerFunc {
	var prerequisitesDone atomic.Bool
	prerequisitesDone.Store(release == nil)
	return func(w http.ResponseWriter, r *http.Request) {
		if database == nil || health == nil {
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
				writeReadyz(w, nil)
			}
			return
		}
		if health.PingWithin(r.Context(), readyzTimeout) != nil {
			writeReadyz(w, []string{"database"})
			return
		}
		writeReadyz(w, nil)
	}
}

type readinessPhase uint8

const (
	readinessWaitingForPrerequisites readinessPhase = iota
	readinessWaitingForRegistration
	readinessWaitingForFinalRead
)

// readinessGate serves probes before the database and the application are open. Only its poller
// can switch to the full handler, so it cannot read any prerequisite after the first ready answer.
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
	// The gate may have opened since ServeHTTP chose the starting mux.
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
		// Do not report ready until the post-registration read opens the gate.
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

// noteMissingAssets records a refusal under the registry lock. A poll that started before the
// refusal cannot clear it, since that read may have seen the build before a prune committed.
func (g *readinessGate) noteMissingAssets() {
	g.mu.Lock()
	g.assetsMissing = true
	g.assetsEpoch++
	g.mu.Unlock()
}

// noteFailedRead records a connection failure during registration until the poller's next successful read.
func (g *readinessGate) noteFailedRead() {
	g.mu.Lock()
	g.readFailed = true
	g.mu.Unlock()
}

// openAfterRegistration hands the poller the full handler. It makes a final asset read before it
// opens the gate; if the assets disappeared while registration waited, it keeps polling for them.
func (g *readinessGate) openAfterRegistration(ctx context.Context, handler http.Handler) bool {
	select {
	case g.registeredHandler <- handler:
	case <-ctx.Done():
		return false
	}
	<-g.pollDone
	return g.served.Load() != nil
}

func (g *readinessGate) poll(ctx context.Context, pool *store.Pool, health *store.HealthProbe, build readiness.Build) {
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
		if g.phase != readinessWaitingForPrerequisites { // The poller is the only writer.
			g.mu.Lock()
			assetsEpoch = g.assetsEpoch
			g.mu.Unlock()
			available, err = readiness.CheckAssets(readCtx, pool, build.DashboardBuild, build.DashboardAssets)
			if err == nil && build.DashboardBuild == "" {
				// CheckAssets does no I/O without a dashboard. Only a database round trip
				// can clear a registration failure or open the gate after the final check.
				err = health.PingWithin(readCtx, readinessPollTimeout)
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

// openStepDatabase retries failed opens. The initial pgx pool dial may outlive cancellation;
// keep it off the boot goroutine so a signal can still drain the starting HTTP server at once. The
// store it answers binds its reads at a cut by histories (openServerStore), with the budget its
// pools open at.
func openStepDatabase(ctx context.Context, boot bootConfig, histories *store.HistoryGate, route *store.Route) (*store.Store, store.Budget) {
	type openedStore struct {
		database *store.Store
		budget   store.Budget
	}
	opened := make(chan openedStore)
	// Per-process worker.
	go func() {
		for ctx.Err() == nil {
			database, budget, err := openServerStore(ctx, boot, histories, route)
			if err == nil {
				select {
				case opened <- openedStore{database, budget}:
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
	case got := <-opened:
		return got.database, got.budget
	case <-ctx.Done():
		return nil, store.Budget{}
	}
}
