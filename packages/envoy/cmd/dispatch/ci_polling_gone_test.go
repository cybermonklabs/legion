package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	noPollingRepository = "acme/widgets"
	noPollingHead       = "1234567890abcdef1234567890abcdef12345678"
	requestedHead       = "fedcba0987654321fedcba0987654321fedcba09"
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
	value := fmt.Sprintf(`{"kind":"verify","owner":"acme","repo":"widgets","number":"8","sha":%q,"generation":1}`, requestedHead)
	if _, err := ciStateBucket(t, natsURL).Put("verify."+cirecord.Key("acme", "widgets", "8", requestedHead), []byte(value)); err != nil {
		t.Fatalf("store the listener's verify request of #8: %v", err)
	}

	github := githubtest.NewCounter(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, payload any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(payload)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/"+noPollingRepository+"/commits/"):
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

	env := githubAppEnv(t, github.URL())
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "500ms"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)

	ciJobs := slices.DeleteFunc(process.startedJobs(t), func(job string) bool { return !strings.Contains(job, "CI") })
	slices.Sort(ciJobs)
	if want := []string{jobs[jobCIIntake].name, jobs[jobCIVerify].name}; !slices.Equal(ciJobs, want) {
		t.Errorf("Dispatch started the CI loops %q, want %q", ciJobs, want)
	}

	ofTheRequest := func(read githubtest.Request) bool {
		return read.Kind != githubtest.Other && strings.Contains(read.Path+"?"+read.Query, requestedHead)
	}
	testwait.Until(t, "Dispatch to read the CI of the head that the listener's request names", func() (string, bool) {
		return github.Summary(), slices.ContainsFunc(github.Requests(), ofTheRequest)
	})
	process.awaitLoggedLine(t, logLine("dispatch duty: leased pass ran", "lease", "delivery-reconcile"))
	for _, read := range github.Requests() {
		if read.Kind != githubtest.Other && !ofTheRequest(read) {
			t.Errorf("Dispatch read CI that no request names: %s %s?%s (%s)", read.Method, read.Path, read.Query, read.Kind)
		}
	}

	answer := process.readHealthz(t, testwait.Context(t))
	if _, listed := answer.reads["ci_reconcile"]; listed || len(answer.reads) == 0 {
		t.Errorf("/healthz's github = %s, want its reads with no ci_reconcile entry", answer.GitHub)
	}
}
