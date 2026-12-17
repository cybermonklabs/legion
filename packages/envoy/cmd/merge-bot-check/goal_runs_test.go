package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

// goalSearchBudget stands in for GitHub's search budget, which every session on the identity
// shares: left calls until reset, and then 30 a minute. serve sends the rate headers GitHub sends
// on a search (X-RateLimit-Resource search, a limit of 30, the calls left and the reset) and
// refuses a search with none left 403, or status where set, as GitHub does, counting it. take,
// when set, is another session that takes every call left after the next search. late is how long
// after the reset it names, a whole second, the budget really resets: GitHub names it in whole
// seconds of its own clock.
type goalSearchBudget struct {
	mu      sync.Mutex
	left    int
	reset   time.Time
	take    bool
	refused int
	late    time.Duration
	status  int
}

func (b *goalSearchBudget) set(left int, reset time.Time, take bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left, b.reset, b.take, b.refused = left, reset, take, 0
}

// fresh is a new minute of the budget, its 30 calls all left.
func (b *goalSearchBudget) fresh() { b.set(30, time.Now().Add(time.Minute), false) }

func (b *goalSearchBudget) refusals() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refused
}

// serve sends one search's rate headers, and its refusal where no call is left; it reports
// whether the search is answered.
func (b *goalSearchBudget) serve(w http.ResponseWriter) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !time.Now().Before(b.reset.Add(b.late)) {
		b.left, b.reset = 30, time.Now().Add(time.Minute)
	}
	refused := b.left == 0
	if refused {
		b.refused++
	} else {
		b.left--
	}
	w.Header().Set("X-RateLimit-Resource", "search")
	w.Header().Set("X-RateLimit-Limit", "30")
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(b.left))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(b.reset.Unix(), 10))
	if refused {
		w.WriteHeader(cmp.Or(b.status, http.StatusForbidden))
		_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		return false
	}
	if b.take {
		b.left, b.take = 0, false
	}
	return true
}

// The budget goal stops at is the core budget, which a response whose X-RateLimit-Resource is core,
// or that names no resource, sets. Another resource's calls left never stop a read: a search
// response's 5 left and a graphql response's 0 leave the core reads going, and a core response's
// 4999, or the 4999 of a response that names no resource, stops the next read.
func TestGoalBudgetNotesOnlyTheCoreBudget(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /<resource>/<calls left>; the resource "none" sends no X-RateLimit-Resource.
		resource, left, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if resource != "none" {
			w.Header().Set("X-RateLimit-Resource", resource)
		}
		w.Header().Set("X-RateLimit-Remaining", left)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		reads   []string
		stopped bool
	}{
		{[]string{"/search/5", "/graphql/0", "/core/6000"}, false},
		{[]string{"/core/4999"}, true},
		{[]string{"/none/4999"}, true},
	} {
		client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
		var answer struct{}
		for _, path := range tc.reads {
			if err := client.get(t.Context(), path, &answer); err != nil {
				t.Fatalf("after %v, %s stopped: %v", tc.reads, path, err)
			}
		}
		err := client.get(t.Context(), "/core/14000", &answer)
		if stopped := err != nil; stopped != tc.stopped || (stopped && !strings.Contains(err.Error(), "4999 calls left")) {
			t.Errorf("after %v the next read gave %v; want a stop %t", tc.reads, err, tc.stopped)
		}
	}
}

// A search waits, while the latest search response said the shared search budget was spent, until
// a second after that budget's reset, and a search GitHub refused because it was spent (403 or
// 429, none left) is sent again after the reset; a core read is not held by a spent search budget.
// With 1 call left the second search waits and none is refused, also when the budget resets half a
// second into the second its reset names; when another session takes the calls left after the
// first search, the second is refused once and then read. Once read, the next search is not held.
func TestGoalSearchesWaitForTheSearchReset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		left    int
		take    bool
		late    time.Duration
		status  int
		refused int
	}{
		{"1 call left", 1, false, 0, 0, 0},
		{"1 call left, the budget resetting half a second into the second it names", 1, false, 500 * time.Millisecond, 0, 0},
		{"another session takes the calls left", 30, true, 0, 0, 1},
		{"another session takes the calls left, refused 429", 30, true, 0, http.StatusTooManyRequests, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reset := time.Now().Truncate(time.Second).Add(2 * time.Second)
			var search goalSearchBudget
			search.set(tc.left, reset, tc.take)
			search.late, search.status = tc.late, tc.status
			var coreAt atomic.Pointer[time.Time]
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/search/issues" {
					if search.serve(w) {
						_, _ = fmt.Fprint(w, `{"total_count":0,"incomplete_results":false,"items":[]}`)
					}
					return
				}
				now := time.Now()
				coreAt.Store(&now)
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-RateLimit-Remaining", "14000")
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
			if _, err := client.searchPRs(t.Context(), "acme/widgets", "is:merged"); err != nil {
				t.Fatalf("first search: %v", err)
			}
			var answer struct{}
			if err := client.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
				t.Fatalf("core read: %v", err)
			}
			if at := coreAt.Load(); at == nil || !at.Before(reset) {
				t.Errorf("the core read came at %v, held for the search reset at %v", at, reset)
			}
			if _, err := client.searchPRs(t.Context(), "acme/widgets", "is:merged"); err != nil {
				t.Fatalf("second search: %v", err)
			}
			if refused := search.refusals(); refused != tc.refused || time.Now().Before(reset) || !client.budget.searchReset.IsZero() {
				t.Errorf("%d searches refused (want %d); the second search done at %v, the reset at %v; the next search held until %v",
					refused, tc.refused, time.Now(), reset, client.budget.searchReset)
			}
		})
	}
}

// A request is sent again only when GitHub refused it for the spent search budget: 403 or 429 with
// X-RateLimit-Resource search and no call left. Another resource's refusal, a search refusal with
// calls left (a secondary limit) and a search answered with no call left are not, and a client with
// no budget sends nothing again.
func TestGoalBudgetResendsOnlyASearchRefusedForTheSpentSearchBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status         int
		resource, left string
		resend         bool
	}{
		{http.StatusForbidden, "search", "0", true},
		{http.StatusTooManyRequests, "search", "0", true},
		{http.StatusForbidden, "core", "0", false},
		{http.StatusForbidden, "graphql", "0", false},
		{http.StatusForbidden, "search", "3", false},
		{http.StatusOK, "search", "0", false},
	} {
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{}}
		resp.Header.Set("X-RateLimit-Resource", tc.resource)
		resp.Header.Set("X-RateLimit-Remaining", tc.left)
		if resend := (&goalBudget{remaining: -1}).refused(resp); resend != tc.resend {
			t.Errorf("%d of %s with %s left: sent again %t, want %t", tc.status, tc.resource, tc.left, resend, tc.resend)
		}
		if tc.resend && (*goalBudget)(nil).refused(resp) {
			t.Errorf("a client with no budget sends %d of %s again", tc.status, tc.resource)
		}
	}
}

// A search response that says the search budget is spent and names no readable reset holds the next
// search a minute, GitHub's search window, rather than sending it into the spent budget.
func TestGoalBudgetHoldsAMinuteForAnUnreadableSearchReset(t *testing.T) {
	t.Parallel()
	for _, reset := range []string{"", "soon"} {
		headers := http.Header{}
		headers.Set("X-RateLimit-Resource", "search")
		headers.Set("X-RateLimit-Remaining", "0")
		if reset != "" {
			headers.Set("X-RateLimit-Reset", reset)
		}
		b := goalBudget{remaining: -1}
		before := time.Now()
		b.note(headers)
		if b.searchReset.Before(before.Add(time.Minute)) || b.searchReset.After(time.Now().Add(time.Minute)) {
			t.Errorf("reset %q holds the next search until %v, want a minute from %v", reset, b.searchReset, before)
		}
	}
}

// searchPRs takes the search's total_count from its first page, with no separate count request,
// since GitHub's search budget is 30 calls a minute: 150 results take their two pages of 100 and
// nothing else. A first page marked incomplete or past GitHub's 1000-result cap is refused, and so
// is a page with no items (held -1 leaves them out) and a search that reads fewer pull requests than
// its total_count.
func TestSearchPRsTakesTheTotalFromTheFirstPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		total, held       int
		incomplete        bool
		err               string
		requests, results int
	}{
		{"150 results", 150, 150, false, "", 2, 150},
		{"incomplete", 150, 150, true, "incomplete", 1, 0},
		{"past the cap", 1001, 1001, false, "incomplete (1001 results)", 1, 0},
		{"short of the total", 150, 100, false, "enumerated 100 of 150", 2, 0},
		{"a page with no items", 0, -1, false, "page 1 has no items", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				size, err1 := strconv.Atoi(r.URL.Query().Get("per_page"))
				page, err2 := strconv.Atoi(r.URL.Query().Get("page"))
				if err1 != nil || err2 != nil || size < 1 || page < 1 {
					t.Errorf("search %s names no page", r.URL)
					size, page = 100, 1
				}
				items := []map[string]int{}
				for n := (page-1)*size + 1; n <= min(page*size, tc.held); n++ {
					items = append(items, map[string]int{"number": n})
				}
				if page*size < tc.held {
					w.Header().Set("Link", fmt.Sprintf(`<https://api.example/search?page=%d>; rel="next"`, page+1))
				}
				body := map[string]any{"total_count": tc.total, "incomplete_results": tc.incomplete, "items": items}
				if tc.held < 0 {
					delete(body, "items")
				}
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			prs, err := client.searchPRs(t.Context(), "acme/widgets", "is:merged")
			if (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) || len(prs) != tc.results || requests.Load() != int64(tc.requests) {
				t.Errorf("%d results and %v after %d requests; want %d, %q and %d", len(prs), err, requests.Load(), tc.results, tc.err, tc.requests)
			}
		})
	}
}
