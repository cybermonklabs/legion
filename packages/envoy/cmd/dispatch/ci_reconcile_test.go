package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	ciReconcileOwner      = "Acme"
	ciReconcileName       = "Widgets"
	ciReconcileRepository = ciReconcileOwner + "/" + ciReconcileName
	ciReconcileHeadSHA    = "abcdef1234567890abcdef1234567890abcdef12"
	ciReconcileVerdictApp = "5341243"
)

func TestCIVerificationReadsWithoutGitHubLoops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	bucket := ciStateBucket(t, natsURL)
	head := cirecord.State{
		Owner: "acme", Repo: "widgets", Number: "17", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		VerifiedRev: 18446744073709551615, VerifiedStream: 1795305734588519172,
	}
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("encode a CI head record: %v", err)
	}
	if _, err := bucket.Put(cirecord.Key(head.Owner, head.Repo, head.Number, head.SHA), encoded); err != nil {
		t.Fatalf("seed a CI head record: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL})
	process.waitHealthy(t)
	issue, _ := process.createIssue(t)
	process.call(t, http.MethodPatch, "/api/v2/projects/STOP", `{"default_repository":"acme/widgets"}`, http.StatusOK)
	path := "/api/v2/ci-verification?issue=" + issue +
		"&owner=acme&repo=widgets&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	body := process.call(t, http.MethodGet, path, "", http.StatusOK)
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode CI verification %s: %v", body, err)
	}
	if len(answer) != 2 || string(answer["verified_rev"]) != `"18446744073709551615"` ||
		string(answer["verified_stream"]) != `"1795305734588519172"` {
		t.Fatalf("CI verification = %s, want only the exact stored decimal strings", body)
	}
	broken := strings.Repeat("b", 40)
	if _, err := bucket.Put(cirecord.Key(head.Owner, head.Repo, head.Number, broken), []byte("{")); err != nil {
		t.Fatalf("seed a CI head record that does not decode: %v", err)
	}
	for _, row := range []struct {
		sha    string
		status int
		code   string
	}{
		{broken, http.StatusInternalServerError, "INTERNAL"},
		{strings.Repeat("c", 40), http.StatusNotFound, "NOT_FOUND"},
	} {
		path := "/api/v2/ci-verification?issue=" + issue + "&owner=acme&repo=widgets&number=17&sha=" + row.sha
		body := process.call(t, http.MethodGet, path, "", row.status)
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != row.code {
			t.Fatalf("CI verification of head %s = %s, want %d %s", row.sha, body, row.status, row.code)
		}
	}
}

func seedCIReconcileHead(t *testing.T, database *store.Store) {
	t.Helper()
	eventAt := time.Now().Add(-time.Hour)
	read := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: ciReconcileRepository, Number: 7, HeadSHA: ciReconcileHeadSHA, HeadRef: "topic", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + ciReconcileRepository + "/pull/7", EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the head row of %s#7: %v", ciReconcileRepository, err)
	}
}

func startCIReconcileGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	installation := map[string]any{
		"id":          1,
		"app_slug":    "cireconcile",
		"permissions": map[string]string{"checks": "read", "pull_requests": "read", "contents": "read"},
	}
	write := func(w http.ResponseWriter, status int, payload any) {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("encode the stand-in's answer: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, installation)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{
			"token":      "ghs_cireconcile",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("Dispatch listed a repository's open pull requests")
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"total_count": 2, "check_runs": []map[string]any{
			{
				"id": 11, "name": "build", "head_sha": ciReconcileHeadSHA,
				"status": "completed", "conclusion": "success",
				"completed_at": "2026-01-02T03:04:05Z",
				"app":          map[string]any{"id": 777},
			},
			{
				"id": 12, "name": "tester", "head_sha": ciReconcileHeadSHA,
				"status": "completed", "conclusion": "success",
				"completed_at": "2026-01-02T03:04:06Z",
				"app":          map[string]any{"id": json.Number(ciReconcileVerdictApp)},
			},
		}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"total_count": 1, "check_suites": []map[string]any{
			{
				"id": 21, "head_sha": ciReconcileHeadSHA,
				"status": "completed", "conclusion": "success",
				"updated_at": "2026-01-02T03:04:07Z",
			},
		}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/hook/deliveries" {
			write(w, http.StatusOK, []any{})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	})
	return githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
}
