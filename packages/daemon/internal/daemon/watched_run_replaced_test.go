package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// GitHub's list can omit a replacement on the first read and show it on the next.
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
		{"a replacement visible only after the recheck delay", `[{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:59:42Z"}]`,
			`[{"id":71,"event":"schedule","created_at":"2026-11-30T04:59:59Z","run_started_at":"2026-11-30T04:59:59Z"},{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:59:42Z"}]`, 200, true, false, 2},
		{"a newer run that started after the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T05:01:00Z"}]`, "", 200, false, false, 2},
		{"a newer run of an event the entry does not name", `[{"id":71,"event":"push","run_started_at":"2026-11-30T04:59:00Z"}]`, "", 200, false, false, 2},
		{"an older run", `[{"id":69,"event":"schedule","run_started_at":"2026-11-30T03:00:00Z"}]`, "", 200, false, false, 2},
		{"no run", `[]`, "", 200, false, false, 2},
		{"a refused read", "", "", 403, false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(ended)
			visibleAt := ended.Add(3 * time.Second)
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
				runs := tc.runs
				if tc.later != "" && !clock.Now().Before(visibleAt) {
					runs = tc.later
				}
				_, _ = w.Write([]byte(`{"workflow_runs":` + runs + `}`))
			}))
			defer server.Close()
			w := &workflowRuntime{tokens: roleTokens{}, githubAPI: server.URL, log: quietLogger(), watchedRunClock: clock}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type result struct {
				replaced bool
				err      error
			}
			done := make(chan result, 1)
			go func() {
				replaced, err := w.watchedRunReplaced(ctx, run)
				done <- result{replaced, err}
			}()
			if tc.reads == 2 {
				armed := testwait.Until(t, "the recheck timer or the completed lookup", func() ([]time.Time, bool) {
					armed := clock.Armed()
					return armed, len(armed) != 0 || len(done) != 0
				})
				if len(armed) != 0 {
					if len(armed) != 1 || !armed[0].Equal(visibleAt) {
						t.Fatalf("recheck deadlines = %v, want just %s", armed, visibleAt)
					}
					clock.Set(visibleAt)
				}
			}
			got := testwait.Receive(t, "replacement lookup", done)
			if (got.err != nil) != tc.fails || got.replaced != tc.replaced {
				t.Fatalf("watchedRunReplaced = %t, %v; want %t and an error %t", got.replaced, got.err, tc.replaced, tc.fails)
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
