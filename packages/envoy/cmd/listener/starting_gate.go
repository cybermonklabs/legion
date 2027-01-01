package main

import (
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type startingGate struct {
	name     string
	logger   *logging.Logger
	mux      atomic.Pointer[http.ServeMux]
	refusals *registrationRefusals
}

func newStartingGate(name string, logger *logging.Logger) *startingGate {
	return &startingGate{name: name, logger: logger}
}

func (g *startingGate) open(mux *http.ServeMux) { g.mux.Store(mux) }

func (g *startingGate) route(r *http.Request) string {
	if mux := g.mux.Load(); mux != nil {
		if _, pattern := mux.Handler(r); pattern != "" {
			return pattern
		}
	}
	return r.Pattern
}

func (g *startingGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := g.mux.Load()
	if mux == nil {
		g.refuse(w, r)
		return
	}
	mux.ServeHTTP(w, r)
}

func (g *startingGate) refuse(w http.ResponseWriter, r *http.Request) {
	g.logger.Warn("request refused while starting",
		slog.String("gate", g.name),
		slog.String("method", callerText(r.Method)),
		requestPath(r),
	)
	if isListRead(r) {
		writeListRefilling(w)
		return
	}
	if r.Method == http.MethodPost && (r.URL.Path == "/v1/roles/set" || r.URL.Path == "/v1/roles/set-if-holder") {
		writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: listenerwire.ServiceStarting, Code: listenerwire.CodeRoleClaimNotWritten})
	} else {
		g.refusals.writeJSON(w, r, refusal.NotReady, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: listenerwire.CodeServiceStarting, Error: listenerwire.ServiceStarting})
	}
	if record := requestRecordOf(r); record != nil {
		record.write(http.StatusServiceUnavailable, outcomeStarting)
	}
}

func (g *startingGate) ahead(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.mux.Load() == nil {
			g.refuse(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isListRead(r *http.Request) bool {
	return r.Method == http.MethodGet && (r.URL.Path == "/v1/sessions" || r.URL.Path == "/v1/interests/")
}

// v1API serves /v1 behind checkRefusalCodes, so the check also judges the 503s the starting gate
// and API auth write before a route runs.
func v1API(auth listenerAPIAuth, gate *startingGate) http.Handler {
	return checkRefusalCodes(auth.refusals.countUncaused(auth.logger, recordMessageRequests(auth.logger, gate.ahead(apiAuth(auth, gate)))))
}

// readyzHandler answers a probe, not a request it refuses, so its 503 names no code.
func readyzHandler(gate *startingGate, served *atomic.Pointer[listenerDeps]) http.HandlerFunc {
	var servedOnce atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		d := served.Load()
		if gate.mux.Load() == nil || d == nil {
			encodeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting"})
			return
		}
		if !servedOnce.Load() {
			if refilling := startingRefill(d); refilling != "" {
				encodeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting", "error": refilling})
				return
			}
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), healthzBudget)
		defer cancel()
		if err := busAnswers(ctx, d); err != nil {
			encodeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "nats unavailable"})
			return
		}
		if !servedOnce.Load() {
			if refilling := startingRefill(d); refilling != "" {
				encodeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "starting", "error": refilling})
				return
			}
			servedOnce.Store(true)
		}
		encodeJSON(w, http.StatusOK, map[string]string{"status": "serving"})
	}
}

func startingRefill(d *listenerDeps) string {
	switch {
	case d.ciStore != nil && !d.ciStore.CacheServable():
		return "ci cache refilling"
	case (d.registry != nil && d.registry.Servable() != nil) || (d.sessions != nil && d.sessions.Servable() != nil):
		return "session list refilling"
	}
	return ""
}
