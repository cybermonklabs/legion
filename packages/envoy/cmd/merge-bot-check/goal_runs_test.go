package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serveCappedGoalRuns(t *testing.T, w http.ResponseWriter, r *http.Request, runs []workflowRun) {
	t.Helper()
	lower, upper, ok := strings.Cut(r.URL.Query().Get("created"), "..")
	if !ok {
		t.Error("run query has no created window")
		http.Error(w, "missing window", 400)
		return
	}
	bound := func(raw string) time.Time {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			value, err = time.Parse(time.DateOnly, raw)
		}
		if err != nil {
			t.Errorf("invalid run query time %q", raw)
		}
		return value
	}
	start, end := bound(lower), bound(upper)
	var matching []workflowRun
	for _, run := range runs {
		if run.CreatedAt.Before(start) || run.CreatedAt.After(end) {
			continue
		}
		if event := r.URL.Query().Get("event"); event != "" && run.Event != event {
			continue
		}
		matching = append(matching, run)
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		t.Error("invalid run-list page")
		http.Error(w, "invalid page", 400)
		return
	}
	available := min(len(matching), 1000)
	from := min((page-1)*100, available)
	through := min(from+100, available)
	if through < available {
		w.Header().Set("Link", fmt.Sprintf(`<https://api.example/runs?page=%d>; rel="next"`, page+1))
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(matching), "workflow_runs": matching[from:through]}); err != nil {
		t.Error(err)
	}
}

func TestGoalRunSliceRequiresACompletePopulation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{"missing total", `{"workflow_runs":[]}`, "total_count"},
		{"saturated", `{"total_count":1000,"workflow_runs":[]}`, "1000-result limit"},
		{"duplicate", `{"total_count":2,"workflow_runs":[{"id":1},{"id":1}]}`, "duplicate"},
		{"empty incomplete", `{"total_count":2,"workflow_runs":[]}`, "enumerated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, tc.body) }))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			start := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
			_, err := client.goalRunSlice(t.Context(), "acme/widgets", "merge_group", start, start.Add(24*time.Hour))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, err)
			}
		})
	}
}

// The runner job-minutes count every ci.yaml run, so goalAllRuns lists runs of every event with
// no event filter. A day of 1500 runs is over GitHub's 1000-result limit, so it is read again in
// halves, each under it, and every run is listed once; 1000 runs created in one second cannot be
// split below a minute and are refused.
func TestGoalAllRunsListsEveryEventAndHalvesABusyDay(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		count int
		step  time.Duration
		want  string
	}{
		{"1500 runs over a day", 1500, 57 * time.Second, ""},
		{"1000 runs in one second", 1000, 0, "1000-result limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := []string{"pull_request", "push", "merge_group"}
			var runs []workflowRun
			for i := range tc.count {
				runs = append(runs, workflowRun{ID: int64(i + 1), Event: events[i%3], CreatedAt: day.Add(30*time.Second + time.Duration(i)*tc.step)})
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("event") {
					t.Errorf("%s filters by event", r.URL)
				}
				serveCappedGoalRuns(t, w, r, runs)
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			got, err := client.goalAllRuns(t.Context(), "acme/widgets", day, day.Add(24*time.Hour))
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("listed %d runs, error %v; want %q", len(got), err, tc.want)
				}
				return
			}
			seen := map[int64]bool{}
			for _, run := range got {
				seen[run.ID] = true
			}
			if err != nil || len(got) != tc.count || len(seen) != tc.count {
				t.Fatalf("listed %d runs (%d distinct), error %v; want all %d", len(got), len(seen), err, tc.count)
			}
		})
	}
}

// The job-minutes reads share the GitHub App installation's hourly budget with every other
// session, so they stop once a response's X-RateLimit-Remaining falls under goalBudgetFloor: run 1
// leaves 6000, run 2 leaves 4999, and run 3 is not read but marked UNKNOWN. A refusal is a read
// error, never an empty job list: run 7's 403 leaves its week's job-minutes UNKNOWN. A job list
// shorter than its total_count is an error too.
func TestGoalJobReadsStopAtTheSharedBudget(t *testing.T) {
	t.Parallel()
	var read []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read = append(read, r.URL.Path)
		if r.URL.Query().Get("filter") != "all" {
			t.Errorf("%s reads one attempt's jobs, not every attempt's", r.URL)
		}
		job := `{"id":1,"status":"completed","started_at":"2026-12-09T06:00:00Z","completed_at":"2026-12-09T06:30:00Z"}`
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/1/jobs":
			w.Header().Set("X-RateLimit-Remaining", "6000")
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[`+job+`]}`)
		case "/repos/acme/widgets/actions/runs/2/jobs":
			w.Header().Set("X-RateLimit-Remaining", "4999")
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[`+job+`]}`)
		case "/repos/acme/widgets/actions/runs/7/jobs":
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
		case "/repos/acme/widgets/actions/runs/8/jobs":
			_, _ = fmt.Fprint(w, `{"total_count":2,"jobs":[`+job+`]}`)
		default:
			t.Errorf("read %s after the budget fell under %d", r.URL, goalBudgetFloor)
		}
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
	got := client.goalRunJobs(t.Context(), "acme/widgets", []workflowRun{{ID: 1}, {ID: 2}, {ID: 3}})
	if len(got) != 3 || len(got[0].Jobs) != 1 || len(got[1].Jobs) != 1 || got[2].Jobs != nil || !strings.Contains(got[2].ReadError, "4999") || len(read) != 2 {
		t.Fatalf("reads %v gave %+v; want runs 1 and 2 read and run 3 stopped at 4999 left", read, got)
	}
	week := goalJobWeek{From: time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC), Runs: got}
	if minutes := goalJobMinutes([]goalJobWeek{week}, week.From); !strings.HasPrefix(minutes, "UNKNOWN") {
		t.Errorf("a week with a run not read reads %s job-minutes", minutes)
	}
	for _, run := range []int64{7, 8} {
		client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
		got := client.goalRunJobs(t.Context(), "acme/widgets", []workflowRun{{ID: run}})
		week := goalJobWeek{From: week.From, Runs: got}
		if len(got) != 1 || got[0].ReadError == "" || got[0].Jobs != nil || !strings.HasPrefix(goalJobMinutes([]goalJobWeek{week}, week.From), "UNKNOWN") {
			t.Errorf("run %d read %+v; want a read error and UNKNOWN job-minutes", run, got)
		}
	}
}

// The budget stops only the client that carries one, which collectGoal sets: every other
// subcommand's client has none, and reads on after a response that says no calls remain.
func TestGoalBudgetStopsOnlyAClientThatCarriesIt(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	var answer struct{}
	plain := apiClient{http: server.Client(), github: server.URL}
	for range 2 {
		if err := plain.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
			t.Fatalf("a client with no budget stopped: %v", err)
		}
	}
	budgeted := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
	if err := budgeted.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
		t.Fatal(err)
	}
	if err := budgeted.get(t.Context(), "/repos/acme/widgets", &answer); err == nil || !strings.Contains(err.Error(), "0 calls left") || reads.Load() != 3 {
		t.Fatalf("the budgeted client's second read gave %v after %d reads; want a stop before the fourth", err, reads.Load())
	}
}
