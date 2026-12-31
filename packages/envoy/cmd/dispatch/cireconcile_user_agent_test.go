package main

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestCIReconcileReadsUnderItsOwnUserAgent builds the CI reconcile as startup_ci_polling.go builds
// it and reads a head's check runs with its client: the read carries ciReconcileUserAgent, so a
// fake GitHub that also serves the CI repair, the backfill and the settler tells it from theirs.
func TestCIReconcileReadsUnderItsOwnUserAgent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	natsClient := connectDispatchPublisher(t, natsURL, natsURL)
	var mu sync.Mutex
	var agents []string
	server := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			mu.Lock()
			agents = append(agents, r.Header.Get("User-Agent"))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
	_, pemText := githubtest.Key(t)
	app := &auth.AppConfig{ID: 4242, ClientID: "Iv1.reconcile", PEM: pemText}
	reconciler, err := ciReconciler(natsClient, database, app, server, "", nil, time.Minute, &registeredInstance{},
		githubrate.NewCounter(), nil, nil, clock.Real(), io.Discard)
	if err != nil || reconciler == nil {
		t.Fatalf("build the CI reconcile: %v, %v", reconciler, err)
	}
	if _, err := reconciler.GitHub.CommitCheckRuns(t.Context(), "ghs_reconcile", "acme", "widgets", strings.Repeat("a", 40), 1, nil); err != nil {
		t.Fatalf("read the head's check runs with the reconcile's client: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(agents) == 0 {
		t.Fatal("the fake took no read of the head's check runs, so the reconcile's User-Agent is unknown")
	}
	for _, agent := range agents {
		if agent != ciReconcileUserAgent {
			t.Errorf("the reconcile's read of the head's check runs carried User-Agent %q, want %q", agent, ciReconcileUserAgent)
		}
	}
}
