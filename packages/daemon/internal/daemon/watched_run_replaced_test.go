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

// GitHub's list can omit a replacement on the first read and show it on the next.
// A newer run still has to start before the cancelled run ended and match the entry's events.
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
		later    string
		status   int
		replaced bool
		fails    bool
		reads    int
	}{
		{"a newer schedule run that started before the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T04:59:00Z"},{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:00:00Z"}]`, "", 200, true, false, 1},
		{"a newer dispatched run that started before the end", `[{"id":72,"event":"workflow_dispatch","run_started_at":"2026-11-30T04:58:00Z"}]`, "", 200, true, false, 1},
		{"a replacement visible only on the second read", `[{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:59:42Z"}]`,
			`[{"id":71,"event":"schedule","created_at":"2026-11-30T04:59:59Z","run_started_at":"2026-11-30T04:59:59Z"},{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:59:42Z"}]`, 200, true, false, 2},
		{"a newer run that started after the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T05:01:00Z"}]`, "", 200, false, false, 2},
		{"a newer run of an event the entry does not name", `[{"id":71,"event":"push","run_started_at":"2026-11-30T04:59:00Z"}]`, "", 200, false, false, 2},
		{"an older run", `[{"id":69,"event":"schedule","run_started_at":"2026-11-30T03:00:00Z"}]`, "", 200, false, false, 2},
		{"no run", `[]`, "", 200, false, false, 2},
		{"a refused read", "", "", 403, false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
				readNumber := len(requests)
				mu.Unlock()
				if tc.status != 200 {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
					return
				}
				runs := tc.runs
				if readNumber == 2 && tc.later != "" {
					runs = tc.later
				}
				_, _ = w.Write([]byte(`{"workflow_runs":` + runs + `}`))
			}))
			defer server.Close()
			w := &workflowRuntime{tokens: roleTokens{}, githubAPI: server.URL, log: quietLogger()}
			replaced, err := w.watchedRunReplaced(context.Background(), run)
			if (err != nil) != tc.fails || replaced != tc.replaced {
				t.Fatalf("watchedRunReplaced = %t, %v; want %t and an error %t", replaced, err, tc.replaced, tc.fails)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != tc.reads {
				t.Fatalf("the reader made %d requests, want %d", len(requests), tc.reads)
			}
			const want = "/repos/acme/gadgets/actions/workflows/nightly.yaml/runs?branch=main&per_page=30 "
			for _, request := range requests {
				if !strings.HasPrefix(request, want) || !strings.HasSuffix(request, "implement-app-token-for-acme") {
					t.Errorf("the reader asked %q, want a read of nightly.yaml's runs on main as the implement App of acme", request)
				}
			}
		})
	}
}
