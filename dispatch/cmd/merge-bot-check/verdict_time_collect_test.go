package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestVerdictTimeCollectsGitHubPullsConcurrentlyAndRetriesThePage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	const repo = "acme/widgets"
	const pullCount = 12
	const firstDay = "2026-12-07"
	arrived := make(chan struct{})
	var inFlight, most, entered, forkReads, secondPageReads atomic.Int32
	var refusedAt, retriedAt atomic.Pointer[time.Time]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := strings.TrimPrefix(req.URL.Path, "/repos/"+repo)
		answer := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		switch {
		case path == "/rulesets":
			answer([]any{})
		case path == "/activity" || req.URL.Path == "/repos/fork/widgets/activity":
			if req.URL.Path == "/repos/fork/widgets/activity" {
				forkReads.Add(1)
			}
			answer([]repoActivity{{Timestamp: verdictDayAt("00:00").Add(-time.Hour)}})
		case path == "/pulls":
			var rows []map[string]any
			for n := pullCount; n > 0; n-- {
				rows = append(rows, map[string]any{"number": n, "state": "open", "created_at": firstDay + "T01:00:00Z"})
			}
			answer(orEmpty(rows))
		case strings.HasPrefix(path, "/pulls/") && !strings.HasSuffix(path, "/reviews"):
			n, err := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
			if err != nil {
				t.Error(err)
				http.NotFound(w, req)
				return
			}
			active := inFlight.Add(1)
			defer inFlight.Add(-1)
			for previous := most.Load(); active > previous; previous = most.Load() {
				if most.CompareAndSwap(previous, active) {
					break
				}
			}
			if entered.Add(1) == 8 {
				close(arrived)
			}
			select {
			case <-arrived:
			case <-ctx.Done():
				return
			}
			answer(map[string]any{"number": n, "created_at": firstDay + "T01:00:00Z", "head": map[string]any{
				"ref": fmt.Sprintf("topic-%d", n), "sha": fmt.Sprintf("head-%d", n), "repo": map[string]any{"full_name": "fork/widgets"},
			}})
		case path == "/issues/3/events":
			if req.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=2>; rel="next"`, req.Host, req.URL.Path))
				answer([]issueEvent{{ID: 3001, Event: "labeled", CreatedAt: verdictDayAt("10:00")}})
				return
			}
			now := time.Now()
			if secondPageReads.Add(1) == 1 {
				refusedAt.Store(&now)
				w.Header().Set("Retry-After", "1")
				http.Error(w, `{"message":"You have exceeded a secondary rate limit"}`, http.StatusTooManyRequests)
				return
			}
			retriedAt.Store(&now)
			answer([]issueEvent{{ID: 3002, Event: "unlabeled", CreatedAt: verdictDayAt("10:01")}})
		case strings.HasSuffix(path, "/events"), strings.HasSuffix(path, "/reviews"):
			answer([]any{})
		case strings.HasSuffix(path, "/check-runs"):
			answer(map[string]any{"total_count": 0, "check_runs": []any{}})
		default:
			t.Errorf("unexpected request %s", req.URL)
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	client := &apiClient{http: server.Client(), github: server.URL, clock: clock.Real()}
	record := verdictTimeRecord{Repo: repo, Day: firstDay}
	client.collectVerdictGitHub(ctx, &record, verdictDayAt("00:00"))
	if got := most.Load(); got != 8 {
		t.Fatalf("peak pull reads = %d, want 8", got)
	}
	if len(record.ReadErrors) != 0 || len(record.PullRequests) != pullCount {
		t.Fatalf("collected %d pulls and errors %v", len(record.PullRequests), record.ReadErrors)
	}
	for i, pull := range record.PullRequests {
		if pull.Number != i+1 {
			t.Fatalf("pull %d at position %d", pull.Number, i)
		}
	}
	if forkReads.Load() != 1 || len(record.HeadActivity["fork/widgets"]) != 1 {
		t.Fatalf("shared fork: %d reads, activity %v", forkReads.Load(), record.HeadActivity)
	}
	var issueIDs []int64
	for _, event := range record.PullRequests[2].IssueEvents {
		issueIDs = append(issueIDs, event.ID)
	}
	if !slices.Equal(issueIDs, []int64{3001, 3002}) || secondPageReads.Load() != 2 {
		t.Fatalf("recorded issue events %v with %d attempts at page 2", issueIDs, secondPageReads.Load())
	}
	if delay := retriedAt.Load().Sub(*refusedAt.Load()); delay < time.Second {
		t.Fatalf("continuation retried after %s, want at least one second", delay)
	}
}

func TestVerdictTimeGitHubBudgetRespectsResetAndBacksOff(t *testing.T) {
	t.Parallel()
	start := verdictDayAt("10:00")
	clk := clocktest.New(start)
	clk.MoveAtEachArm(t)
	var tries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/last-allowed":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(start.Add(5*time.Second).Unix(), 10))
		case "/secondary":
			attempt := tries.Add(1)
			switch attempt {
			case 1:
				if elapsed := clk.Now().Sub(start); elapsed <= 5*time.Second {
					t.Errorf("the next read reached GitHub before primary budget reset: %s", elapsed)
				}
				fallthrough
			case 2:
				http.Error(w, `{"message":"You have exceeded a secondary rate limit"}`, http.StatusForbidden)
				return
			}
		case "/permission":
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		default:
			t.Errorf("unexpected path %s", req.URL.Path)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	client := &apiClient{http: server.Client(), github: server.URL, clock: clk, verdictBudget: &verdictReadBudget{clock: clk}}
	for _, path := range []string{"/last-allowed", "/secondary"} {
		if _, _, err := client.request(t.Context(), http.MethodGet, path, nil); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := clk.Now().Sub(start); elapsed < 3*time.Minute+5*time.Second || tries.Load() != 3 {
		t.Fatalf("secondary backoff elapsed %s across %d requests, want a minute and then two minutes", elapsed, tries.Load())
	}
	before := clk.Now()
	if _, _, err := client.request(t.Context(), http.MethodGet, "/permission", nil); err == nil || !clk.Now().Equal(before) {
		t.Fatalf("an ordinary permission refusal triggered a retry: %v", err)
	}
}

func TestVerdictTimeListsHistoricalPullsByCreation(t *testing.T) {
	t.Parallel()
	var pages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if req.URL.Path != "/repos/acme/widgets/pulls" || q.Get("state") != "all" ||
			q.Get("sort") != "created" || q.Get("direction") != "asc" {
			http.Error(w, "updated pull requests move across pages and state lists", http.StatusConflict)
			return
		}
		pages.Add(1)
		if q.Get("page") == "1" {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?state=all&sort=created&direction=asc&page=2>; rel="next"`, req.Host, req.URL.Path))
			fmt.Fprint(w, `[
				{"number":1,"state":"closed","created_at":"2026-11-29T10:00:00Z","closed_at":"2026-12-05T12:00:00Z"},
				{"number":2,"state":"closed","created_at":"2026-11-30T10:00:00Z","closed_at":"2026-12-07T12:00:00Z"}
			]`)
			return
		}
		fmt.Fprint(w, `[
			{"number":3,"state":"open","created_at":"2026-12-07T18:00:00Z","closed_at":null},
			{"number":4,"state":"open","created_at":"2026-12-08T00:00:00Z","closed_at":null}
		]`)
	}))
	defer server.Close()
	client := &apiClient{http: server.Client(), github: server.URL}
	day := verdictDayAt("00:00")
	got, err := client.intervalPullNumbers(t.Context(), "acme/widgets", day, day.AddDate(0, 0, 1))
	if err != nil || !slices.Equal(got, []int{2, 3}) || pages.Load() != 2 {
		t.Fatalf("listed %v across %d pages: %v, want pulls 2 and 3 from both pages", got, pages.Load(), err)
	}
}

// The event log is read page by page, newest first, and an empty page ends the read: the log may
// hold no event at all, or exactly one full page of them, whose next page is empty. Each log holds
// ids 1 to its size, three of them rank changes of ACME-12 on the day.
func TestVerdictTimeReadsAnEmptyEventLogPage(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		size    int
		want    int
		befores []string
	}{
		{"no event at all", 0, 0, []string{""}},
		{"exactly one full page", 1000, 3, []string{"", "1"}},
		{"one event short of a full page", 999, 3, []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := make([]map[string]any, tc.size)
			for i := range tc.size {
				events[i] = map[string]any{"id": i + 1, "issue_key": nil, "type": "comment.created", "created_at": "2026-12-07T12:00:00Z", "payload": map[string]any{}}
				if i < 3 {
					events[i] = map[string]any{"id": i + 1, "issue_key": "ACME-12", "type": "issue.updated", "created_at": "2026-12-07T12:00:00Z",
						"payload": map[string]any{"changed": []string{"rank"}}}
				}
			}
			var mu sync.Mutex
			befores := []string{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/events" {
					http.NotFound(w, r)
					return
				}
				query := r.URL.Query()
				mu.Lock()
				befores = append(befores, query.Get("before"))
				mu.Unlock()
				limit, _ := strconv.Atoi(query.Get("limit"))
				before := tc.size + 1
				if query.Has("before") {
					before, _ = strconv.Atoi(query.Get("before"))
				}
				page := []map[string]any{}
				for id := before - 1; id >= 1 && len(page) < limit; id-- {
					page = append(page, events[id-1])
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"items": page, "total": nil})
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), dispatch: server.URL}
			var panicked any
			read, err := func() ([]dispatchEvent, error) {
				defer func() { panicked = recover() }()
				return c.verdictEvents(context.Background(), day)
			}()
			if panicked != nil {
				t.Fatalf("the read of the event log panicked: %v", panicked)
			}
			if err != nil || len(read) != tc.want {
				t.Errorf("read %d events, error %v; want %d events and no error", len(read), err, tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(befores, tc.befores) {
				t.Errorf("read the pages before %q, want %q", befores, tc.befores)
			}
		})
	}
}
