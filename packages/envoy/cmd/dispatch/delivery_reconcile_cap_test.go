package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ciRepairDeadline chan time.Duration

func (d ciRepairDeadline) Run(_ context.Context, deadline time.Time) {
	select {
	case d <- time.Until(deadline):
	default:
	}
}

type ciResultsListings struct {
	mu      sync.Mutex
	created map[string][]string
}

func (l *ciResultsListings) first(workflow string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.created[workflow]) == 0 {
		return "", false
	}
	return l.created[workflow][0], true
}

func TestACapLeavesTheDeliveryReconcilePassItsProductionBounds(t *testing.T) {
	t.Parallel()
	const periodCap, answerAfter = time.Second, 500 * time.Millisecond
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo) values ('CAP', 'CAP', 'alice', 'acme/results')`); err != nil {
		t.Fatalf("seed the project whose default repository the CI-results repair lists: %v", err)
	}
	listings := &ciResultsListings{created: map[string][]string{}}
	write := func(w http.ResponseWriter, status int, payload any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(payload)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "capped", "permissions": map[string]string{"actions": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{"token": "ghs_capped", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/{workflow...}", func(w http.ResponseWriter, r *http.Request) {
		workflow, runs := strings.CutSuffix(r.PathValue("workflow"), "/runs")
		if !runs {
			write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		listings.mu.Lock()
		listings.created[workflow] = append(listings.created[workflow], r.URL.Query().Get("created"))
		listings.mu.Unlock()
		testwait.Pause(answerAfter)
		write(w, http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	server := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pem := githubtest.Key(t)
	github, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.capped", PEM: pem}, server.URL)
	if err != nil {
		t.Fatalf("build the App's GitHub client: %v", err)
	}
	repair := make(ciRepairDeadline, 1)
	reconcile := delivery.NewReconcile(database.Pool, github, nil, nil).
		WithCIResults(delivery.NewCIResultsRepair(database.Pool, github)).WithCIRepair(repair).FirstPassAtStart()
	periods := (&bootConfig{PeriodCap: periodCap}).loopPeriods()
	periods.timeDeliveryReconcile(reconcile)
	began := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		reconcile.Run(ctx, storetest.Leases(t, database.Pool))
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})

	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	bound := time.After(6 * time.Second)
	for listed := false; !listed; {
		select {
		case <-poll.C:
			_, listed = listings.first(contracts.CIResultsPath)
		case <-bound:
			t.Fatalf("under a %s cap no pass listed the %s runs after GitHub took %s to answer the %s listing: the CI-results repair's share of the pass ends at a fifth of the cap, not of production's %s",
				periodCap, contracts.CIResultsPath, answerAfter, contracts.CIResultsPushPath, delivery.ReconcileInterval)
		}
	}
	first, _ := listings.first(contracts.CIResultsPushPath)
	since, err := time.Parse(time.RFC3339, strings.Split(first, "..")[0])
	if err != nil {
		t.Fatalf("read the first listing's created window %q: %v", first, err)
	}
	if reach := began.Sub(since); reach < delivery.CIResultsRecentReach+delivery.ReconcileInterval-10*time.Second {
		t.Errorf("under a %s cap the first CI-results listing reaches back %s from the pass, want CIResultsRecentReach and production's %s", periodCap, reach, delivery.ReconcileInterval)
	}
	if left := testwait.Receive(t, "the CI repair's deadline", repair); left < delivery.ReconcileInterval-5*time.Second {
		t.Errorf("under a %s cap the CI repair ends %s after it starts, want production's %s: the cap moves no deadline", periodCap, left, delivery.ReconcileInterval)
	}
}
