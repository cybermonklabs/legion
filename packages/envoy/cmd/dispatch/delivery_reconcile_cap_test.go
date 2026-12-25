package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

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

// ciResultsListing is one listing of a workflow's runs the CI-results repair asked GitHub for: the
// window it asked and how long the request had left until its deadline.
type ciResultsListing struct {
	created string
	left    time.Duration
}

type ciResultsListings struct {
	base     http.RoundTripper
	listings chan ciResultsListing
}

func (t ciResultsListings) RoundTrip(r *http.Request) (*http.Response, error) {
	if deadline, bounded := r.Context().Deadline(); bounded && strings.HasSuffix(r.URL.Path, "/runs") {
		select {
		case t.listings <- ciResultsListing{created: r.URL.Query().Get("created"), left: time.Until(deadline)}:
		default:
		}
	}
	return t.base.RoundTrip(r)
}

func TestACapLeavesTheDeliveryReconcilePassItsProductionBounds(t *testing.T) {
	t.Parallel()
	const periodCap = time.Second
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo) values ('CAP', 'CAP', 'alice', 'acme/results')`); err != nil {
		t.Fatalf("seed the project whose default repository the CI-results repair lists: %v", err)
	}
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
		if !strings.HasSuffix(r.PathValue("workflow"), "/runs") {
			write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		write(w, http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	server := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pem := githubtest.Key(t)
	listings := make(chan ciResultsListing, 1)
	github, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.capped", PEM: pem}, server.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: ciResultsListings{base: http.DefaultTransport, listings: listings}}))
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

	first := testwait.Receive(t, "the CI-results repair's first listing", listings)
	if first.left <= periodCap {
		t.Errorf("under a %s cap the first CI-results listing had %s left, want the repair's share of production's pass of %s: the cap moves no deadline", periodCap, first.left, delivery.ReconcileInterval)
	}
	since, err := time.Parse(time.RFC3339, strings.Split(first.created, "..")[0])
	if err != nil {
		t.Fatalf("read the first listing's created window %q: %v", first.created, err)
	}
	if reach := began.Sub(since); reach < delivery.CIResultsRecentReach+delivery.ReconcileInterval-10*time.Second {
		t.Errorf("under a %s cap the first CI-results listing reaches back %s from the pass, want CIResultsRecentReach and production's %s", periodCap, reach, delivery.ReconcileInterval)
	}
	if left := testwait.Receive(t, "the CI repair's deadline", repair); left < delivery.ReconcileInterval-5*time.Second {
		t.Errorf("under a %s cap the CI repair ends %s after it starts, want production's %s: the cap moves no deadline", periodCap, left, delivery.ReconcileInterval)
	}
}
