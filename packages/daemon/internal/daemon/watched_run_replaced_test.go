package daemon

import (
	"context"
	"errors"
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
		name        string
		runs        string
		later       string
		refusedRead int
		replaced    bool
		fails       bool
		reads       int
		interrupted error
	}{
		{"a newer schedule run that started before the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T04:59:00Z"},{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:00:00Z"}]`, "", 0, true, false, 1, nil},
		{"a newer dispatched run that started before the end", `[{"id":72,"event":"workflow_dispatch","run_started_at":"2026-11-30T04:58:00Z"}]`, "", 0, true, false, 1, nil},
		{"a replacement visible only after the recheck delay", `[{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:59:42Z"}]`,
			`[{"id":71,"event":"schedule","created_at":"2026-11-30T04:59:59Z","run_started_at":"2026-11-30T04:59:59Z"},{"id":70,"event":"schedule","run_started_at":"2026-11-30T04:59:42Z"}]`, 0, true, false, 2, nil},
		{"a newer run that started after the end", `[{"id":71,"event":"schedule","run_started_at":"2026-11-30T05:01:00Z"}]`, "", 0, false, false, 2, nil},
		{"a newer run of an event the entry does not name", `[{"id":71,"event":"push","run_started_at":"2026-11-30T04:59:00Z"}]`, "", 0, false, false, 2, nil},
		{"an older run", `[{"id":69,"event":"schedule","run_started_at":"2026-11-30T03:00:00Z"}]`, "", 0, false, false, 2, nil},
		{"no run", `[]`, "", 0, false, false, 2, nil},
		{"the first read is refused", "", "", 1, false, true, 1, nil},
		{"the second read is refused", `[]`, "", 2, false, true, 2, nil},
		{"the deadline ends during the wait for the second read", `[]`, "", 0, false, true, 1, context.DeadlineExceeded},
		{"the caller cancels during the wait for the second read", `[]`, "", 0, false, true, 1, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(ended)
			visibleAt := ended.Add(8 * time.Second)
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
				read := len(requests)
				mu.Unlock()
				if read == tc.refusedRead {
					w.WriteHeader(http.StatusForbidden)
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
			const deadline = time.Second
			if tc.interrupted == context.DeadlineExceeded {
				var cancelDeadline context.CancelFunc
				ctx, cancelDeadline = clock.WithTimeout(ctx, deadline)
				defer cancelDeadline()
			}
			type result struct {
				replaced bool
				err      error
			}
			done := make(chan result, 1)
			go func() {
				replaced, err := w.watchedRunReplaced(ctx, run)
				done <- result{replaced, err}
			}()
			if tc.reads == 2 || tc.interrupted != nil {
				wantArmed := 1
				if tc.interrupted == context.DeadlineExceeded {
					wantArmed++ // The deadline is already armed before the lookup begins.
				}
				armed := testwait.Until(t, "the recheck timer or the completed lookup", func() ([]time.Time, bool) {
					armed := clock.Armed()
					return armed, len(armed) >= wantArmed || len(done) != 0
				})
				if len(armed) > wantArmed {
					t.Fatalf("recheck armed %v, want %d deadlines", armed, wantArmed)
				}
				if len(armed) == wantArmed {
					switch tc.interrupted {
					case context.DeadlineExceeded:
						clock.Advance(deadline)
					case context.Canceled:
						cancel()
					default:
						if !armed[0].Equal(visibleAt) {
							t.Fatalf("recheck deadline = %s, want %s", armed[0], visibleAt)
						}
						clock.Set(visibleAt.Add(-time.Nanosecond))
						if pending := clock.Armed(); len(pending) != 1 || !pending[0].Equal(visibleAt) {
							t.Fatalf("recheck timer fired before %s: pending %v", visibleAt, pending)
						}
						clock.Set(visibleAt)
					}
				}
			}
			got := testwait.Receive(t, "replacement lookup", done)
			if (got.err != nil) != tc.fails || got.replaced != tc.replaced {
				t.Fatalf("watchedRunReplaced = %t, %v; want %t and an error %t", got.replaced, got.err, tc.replaced, tc.fails)
			}
			if tc.interrupted != nil &&
				(!errors.Is(got.err, tc.interrupted) || !strings.Contains(got.err.Error(), "wait to read the runs of acme/gadgets/nightly.yaml on main again")) {
				t.Errorf("wait error = %v, want %v while waiting to read nightly.yaml on main again", got.err, tc.interrupted)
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
