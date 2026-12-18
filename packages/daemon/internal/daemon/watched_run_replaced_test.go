package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// The daemon answers whether a newer run replaced a cancelled run of a watched workflow from one
// read of the workflow's runs on the run's branch, as the implement App: replaced exactly when a
// run with a larger id, of an event the entry names, started before the cancelled run ended. A run
// that started after the end, one of another event, an older run, and a list with none of these
// are no replacement; a read GitHub refuses is the reader's error, so the alert says the read was
// not made. The request names the workflow file, the branch and the token's App and owner.
func TestAWatchedRunIsReplacedOnlyByANewerRunOfAnEntrysEventThatStartedBeforeItEnded(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC)
	run := intake.WatchedRun{
		Workflow: config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml",
			Events: []string{"schedule", "workflow_dispatch"}},
		Event: "schedule", Conclusion: "cancelled", RunID: 70, Attempt: 1, Branch: "main", EndedAt: ended,
	}
	for _, tc := range []struct {
		name     string
		runs     string
		status   int
		replaced bool
		fails    bool
	}{
		{"a newer schedule run that started before the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T04:59:00Z"},{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:00:00Z"}]`, 200, true, false},
		{"a newer dispatched run that started before the end", `[{"id":72,"event":"workflow_dispatch","run_started_at":"2026-11-30T04:58:00Z"}]`, 200, true, false},
		{"a newer run that started after the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T05:01:00Z"}]`, 200, false, false},
		{"a newer run of an event the entry does not name", `[{"id":71,"event":"push","run_started_at":"2026-11-30T04:59:00Z"}]`, 200, false, false},
		{"an older run", `[{"id":69,"event":"schedule","run_started_at":"2026-11-30T03:00:00Z"}]`, 200, false, false},
		{"no run", `[]`, 200, false, false},
		{"a refused read", "", 403, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
				mu.Unlock()
				if tc.status != 200 {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
					return
				}
				_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":` + tc.runs + `}`))
			}))
			defer server.Close()
			w := &workflowRuntime{tokens: roleTokens{}, githubAPI: server.URL, log: quietLogger()}
			replaced, err := w.watchedRunReplaced(context.Background(), run)
			if (err != nil) != tc.fails || replaced != tc.replaced {
				t.Fatalf("watchedRunReplaced = %t, %v; want %t and an error %t", replaced, err, tc.replaced, tc.fails)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != 1 || !strings.HasPrefix(requests[0],
				"/repos/acme/gadgets/actions/workflows/nightly.yaml/runs?branch=main&per_page=30 ") ||
				!strings.HasSuffix(requests[0], "implement-app-token-for-acme") {
				t.Fatalf("the reader asked %v, want one read of nightly.yaml's runs on main as the implement App of acme", requests)
			}
		})
	}
}
