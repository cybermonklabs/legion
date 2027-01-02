package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/listenerwire"
)

const healthzDeadline = 5 * time.Second

type healthAnswer struct {
	code int
	body listenerwire.Health
}

func healthzHandler(deps *atomic.Pointer[listenerDeps], missing *missingBuckets, issuers func(*listenerwire.Health)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthzDeadline)
		defer cancel()
		answered := make(chan healthAnswer, 1)
		go func() {
			if d := deps.Load(); d != nil {
				answered <- listenerHealth(ctx, d, missing)
				return
			}
			if names := missing.list(); len(names) > 0 {
				answered <- waitingForBuckets(names)
				return
			}
			answered <- healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{Status: listenerwire.HealthStarting}}
		}()
		var answer healthAnswer
		select {
		case answer = <-answered:
		case <-ctx.Done():
			answer = healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{
				Status: listenerwire.HealthUnhealthy,
				Error:  "health checks did not finish within " + healthzDeadline.String(),
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		writeHealth(w, answer, issuers)
	}
}

func unhealthy(body listenerwire.Health) healthAnswer {
	body.Status = listenerwire.HealthUnhealthy
	return healthAnswer{http.StatusServiceUnavailable, body}
}

func listenerHealth(ctx context.Context, d *listenerDeps, missing *missingBuckets) healthAnswer {
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, storeRequestWaitOr(healthzBudget))
	defer cancel()
	if err := busAnswers(ctx, d); err != nil {
		return unhealthy(listenerwire.Health{Error: "nats unavailable"})
	}
	held := missing.list()
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if err := c.cache.WatchErr(); err != nil {
			if len(c.buckets) > 0 {
				if gone := readBuckets(ctx, d.client.JS(), c.buckets).missing; len(gone) > 0 {
					held = append(held, gone...)
					continue
				}
			}
			return dependencyHealth(c.name+" KV watcher", err, true)
		}
	}
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if answered, err := healthzPing(ctx, d.client.Connection(), c.cache); err != nil {
			if answered && errors.Is(err, nats.ErrStreamNotFound) && len(c.buckets) > 0 {
				if gone := readBuckets(ctx, d.client.JS(), c.buckets).missing; len(gone) > 0 {
					held = append(held, gone...)
					continue
				}
			}
			return dependencyHealth(c.name+" KV", err, !answered || c.cache.WatchErr() != nil ||
				errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, bus.ErrRequestLostWithConnection))
		}
	}
	response := listenerwire.Health{Status: listenerwire.HealthHealthy}
	if d.ciStore == nil {
		response.CICache = "not_applicable"
	}
	return okAnswer(response, d, held)
}

const healthzBudget = 3 * time.Second

func busAnswers(ctx context.Context, d *listenerDeps) error {
	conn := d.client.Connection()
	_, _, err := bus.Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, conn.FlushWithContext(ctx) })
	return err
}

func healthzPing(ctx context.Context, conn *nats.Conn, cache kvCache) (answered bool, err error) {
	_, answered, err = bus.Bounded(ctx, conn, func() (struct{}, error) { return struct{}{}, cache.Ping() })
	return answered, err
}

func dependencyHealth(dependency string, err error, terminal bool) healthAnswer {
	body := listenerwire.Health{Status: listenerwire.HealthDegraded, Error: dependencyUnavailable(dependency, err)}
	if terminal {
		return unhealthy(body)
	}
	return healthAnswer{http.StatusOK, body}
}

func okAnswer(response listenerwire.Health, d *listenerDeps, held []string) healthAnswer {
	if len(held) > 0 {
		slices.Sort(held)
		return missingBucketHealth(held)
	}
	for _, c := range d.caches {
		if err := c.cache.ReadErr(); err != nil {
			carryReport(&response, c.name+" KV read", err)
		}
	}
	if stall, hookErr := d.client.HookStall(); stall >= bus.RepairGrace {
		carryReport(&response, "KV watch rebuild", hookStallError("rebuild", stall, hookErr))
	}
	return healthAnswer{http.StatusOK, response}
}

func carryReport(response *listenerwire.Health, dependency string, err error) {
	reported := dependencyUnavailable(dependency, err)
	if response.Error != "" {
		reported = response.Error + "; " + reported
	}
	response.Status = listenerwire.HealthDegraded
	response.Error = reported
}

func writeHealth(w http.ResponseWriter, answer healthAnswer, issuers func(*listenerwire.Health)) {
	if issuers != nil {
		issuers(&answer.body)
	}
	w.WriteHeader(answer.code)
	_ = json.NewEncoder(w).Encode(answer.body)
}

func dependencyUnavailable(dependency string, err error) string {
	return dependency + " unavailable: " + err.Error()
}

func hookStallError(step string, stall time.Duration, hookErr error) error {
	err := fmt.Errorf("no %s has succeeded for %s", step, stall.Round(time.Second))
	if hookErr != nil {
		err = fmt.Errorf("%w (%w)", hookErr, err)
	}
	return err
}

func refusedCredential(start *startup.Start, next http.Handler, issuers func(*listenerwire.Health)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refusal, refused := start.CredentialRefusal()
		if !refused {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeHealth(w, healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{
			Status: listenerwire.HealthUnhealthy,
			Error:  "nats credential refused: " + refusal,
		}}, issuers)
	})
}

func registerProbeRoutes(mux *http.ServeMux, deps *atomic.Pointer[listenerDeps], missing *missingBuckets, start *startup.Start, issuers func(*listenerwire.Health)) {
	mux.Handle("/healthz", refusedCredential(start, healthzHandler(deps, missing, issuers), issuers))
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
}

func readyzHandler(gate *startup.Gate, served *atomic.Pointer[listenerDeps]) http.HandlerFunc {
	var servedOnce atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		d := served.Load()
		if !gate.Opened() || d == nil {
			answer.Probe(w, http.StatusServiceUnavailable, map[string]string{"status": "starting"})
			return
		}
		if !servedOnce.Load() {
			if refilling := startingRefill(d); refilling != "" {
				answer.Probe(w, http.StatusServiceUnavailable, map[string]string{"status": "starting", "error": refilling})
				return
			}
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), healthzBudget)
		defer cancel()
		if err := busAnswers(ctx, d); err != nil {
			answer.Probe(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "nats unavailable"})
			return
		}
		if !servedOnce.Load() {
			if refilling := startingRefill(d); refilling != "" {
				answer.Probe(w, http.StatusServiceUnavailable, map[string]string{"status": "starting", "error": refilling})
				return
			}
			servedOnce.Store(true)
		}
		answer.Probe(w, http.StatusOK, map[string]string{"status": "serving"})
	}
}

func startingRefill(d *listenerDeps) string {
	if d.ciStore != nil && !d.ciStore.CacheServable() {
		return "ci cache refilling"
	}
	return ""
}
