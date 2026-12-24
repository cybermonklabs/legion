package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	noPollingRepository = "acme/widgets"
	noPollingHead       = "1234567890abcdef1234567890abcdef12345678"
)

func TestADispatchProcessReadsNoHeadsCIFromGitHubOfItsOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	eventAt, checkedAt := time.Now().Add(-time.Hour), time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: noPollingRepository, Number: 7, HeadSHA: noPollingHead, HeadRef: "topic", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + noPollingRepository + "/pull/7", EventAt: &eventAt, CheckedAt: &checkedAt,
	}); err != nil {
		t.Fatalf("store the open head of %s#7: %v", noPollingRepository, err)
	}
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)

	var mu sync.Mutex
	var headReads []string
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, payload any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(payload)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/"+noPollingRepository+"/commits/"+noPollingHead+"/"):
			mu.Lock()
			headReads = append(headReads, r.Method+" "+r.URL.Path)
			mu.Unlock()
			answer(http.StatusOK, map[string]any{"total_count": 0, "check_runs": []any{}, "check_suites": []any{}, "statuses": []any{}})
		case r.URL.Path == "/app/hook/deliveries":
			answer(http.StatusOK, []any{})
		case strings.HasSuffix(r.URL.Path, "/installation"):
			answer(http.StatusOK, map[string]any{"id": 1, "permissions": map[string]string{"checks": "read", "pull_requests": "read"}})
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			answer(http.StatusCreated, map[string]any{"token": "ghs_nopolling", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1s"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)

	const reconcileRan = `msg="dispatch duty: leased pass ran" lease=delivery-reconcile`
	testwait.Until(t, "the delivery reconcile to run 8 passes, 1 s apart, a span longer than the old verify loop's 5 s", func() (fmt.Stringer, bool) {
		return process.Output, strings.Count(process.Output.String(), reconcileRan) >= 8
	})

	answer := process.readHealthz(t, testwait.Context(t))
	if _, listed := answer.reads["ci_reconcile"]; listed || len(answer.reads) == 0 {
		t.Errorf("/healthz's github = %s, want its reads with no ci_reconcile entry", answer.GitHub)
	}
	mu.Lock()
	reads := append([]string(nil), headReads...)
	mu.Unlock()
	if len(reads) != 0 {
		t.Errorf("Dispatch read the open head's CI from GitHub on its own: %q", reads)
	}
	for _, line := range []string{"lease=ci-reconcile", "lease=ci-verify", `msg="ci reconcile`, `msg="ci verify`} {
		if strings.Contains(process.Output.String(), line) {
			t.Errorf("Dispatch logged %q: a CI polling loop ran", line)
		}
	}
}
