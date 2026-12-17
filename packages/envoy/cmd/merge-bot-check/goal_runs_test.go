package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// The job-minutes reads share the GitHub App installation's hourly core budget with every other
// session, so once a response says goalBudgetFloor or fewer calls are left they wait for that
// budget's reset and go on: run 1 leaves 6000, run 2 leaves 4999 until a reset 2 seconds on, and run
// 3 is read after the reset, so the week's job-minutes are read whole. A refusal that is no rate
// limit is a read error, never an empty job list: run 7's 403, with calls left, leaves its week's
// job-minutes UNKNOWN. A job list shorter than its total_count is an error too.
func TestGoalJobReadsWaitAtTheSharedBudget(t *testing.T) {
	t.Parallel()
	reset := time.Now().Truncate(time.Second).Add(2 * time.Second)
	var mu sync.Mutex
	var read []string
	early := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, r.URL.Path)
		if r.URL.Query().Get("filter") != "all" {
			t.Errorf("%s reads one attempt's jobs, not every attempt's", r.URL)
		}
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Remaining", "6000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		job := `{"id":1,"status":"completed","started_at":"2026-12-09T06:00:00Z","completed_at":"2026-12-09T06:30:00Z"}`
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/1/jobs":
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[`+job+`]}`)
		case "/repos/acme/widgets/actions/runs/2/jobs":
			w.Header().Set("X-RateLimit-Remaining", "4999")
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[`+job+`]}`)
		case "/repos/acme/widgets/actions/runs/3/jobs":
			if time.Now().Before(reset) {
				early++
			}
			w.Header().Set("X-RateLimit-Remaining", "14000")
			_, _ = fmt.Fprint(w, `{"total_count":1,"jobs":[`+job+`]}`)
		case "/repos/acme/widgets/actions/runs/7/jobs":
			w.Header().Set("X-RateLimit-Remaining", "9000")
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		case "/repos/acme/widgets/actions/runs/8/jobs":
			_, _ = fmt.Fprint(w, `{"total_count":2,"jobs":[`+job+`]}`)
		default:
			t.Errorf("read %s", r.URL)
		}
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
	got := client.goalRunJobs(t.Context(), "acme/widgets", []workflowRun{{ID: 1}, {ID: 2}, {ID: 3}})
	week := goalJobWeek{From: time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC), Runs: got}
	mu.Lock()
	reads, readEarly := len(read), early
	mu.Unlock()
	if minutes := goalJobMinutes([]goalJobWeek{week}, week.From); minutes != "90 over 3 runs" || reads != 3 || readEarly != 0 {
		t.Fatalf("%d reads, %d before the reset, gave %+v and %s job-minutes; want runs 1 to 3 read, run 3 after the reset, and 90 over 3 runs", reads, readEarly, got, minutes)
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

// The budget holds only the client that carries one, which collectGoal sets: every other
// subcommand's client has none and reads on after a response that says no calls remain. A budgeted
// client sends nothing while the core budget is at goalBudgetFloor or under it: after a response
// that leaves exactly 5000, its next read waits for the reset and a second more, since GitHub names
// the reset in whole seconds of its own clock; here the budget resets half a second into the
// second it names, and no read comes before that. A reset the response names that is already past
// by this clock, 10 seconds, still holds the next read a second, since it has not always passed by
// GitHub's: here the budget resets half a second after the response. A core read GitHub refuses
// with none left is sent again after the reset.
func TestGoalBudgetHoldsOnlyAClientThatCarriesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		budget bool
		status int
		left   string
		reads  int
		held   bool
		past   bool
	}{
		{"a client with no budget", false, http.StatusOK, "0", 2, false, false},
		{"5000 left", true, http.StatusOK, "5000", 2, true, false},
		{"4999 left until a reset already past by this clock", true, http.StatusOK, "4999", 2, true, true},
		{"refused with none left", true, http.StatusForbidden, "0", 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reset := time.Now().Truncate(time.Second).Add(2 * time.Second)
			resets := reset.Add(500 * time.Millisecond)
			if tc.past {
				reset, resets = time.Now().Add(-10*time.Second).Truncate(time.Second), time.Now().Add(500*time.Millisecond)
			}
			var mu sync.Mutex
			requests, early := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				requests++
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				if time.Now().Before(resets) {
					if requests > 1 {
						early++
					}
					w.Header().Set("X-RateLimit-Remaining", tc.left)
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, `{}`)
					return
				}
				w.Header().Set("X-RateLimit-Remaining", "14000")
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			if tc.budget {
				client.budget = &goalBudget{remaining: -1}
			}
			var answer struct{}
			for range tc.reads {
				if err := client.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
					t.Fatalf("read: %v", err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if requests != 2 || (tc.held && (early != 0 || time.Now().Before(resets))) || (!tc.held && early != 1) {
				t.Errorf("%d requests, %d of them while the budget was at or under the floor, done at %v (the budget resets at %v); want 2 requests, held %t",
					requests, early, time.Now(), resets, tc.held)
			}
		})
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

// The budget goal holds at is the core budget, which a response whose X-RateLimit-Resource is core,
// or that names no resource, sets. Another resource's calls left are not the core budget's: after
// a core response's 6000, a search response's 5 left and a graphql response's 0 leave it at 6000,
// while a core response's 4999, or the 4999 of a response that names no resource, set it. Each
// response names a reset of now, so a hold from a wrong reading ends within a second.
func TestGoalBudgetNotesOnlyTheCoreBudget(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /<resource>/<calls left>; the resource "none" sends no X-RateLimit-Resource.
		resource, left, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if resource != "none" {
			w.Header().Set("X-RateLimit-Resource", resource)
		}
		w.Header().Set("X-RateLimit-Remaining", left)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Unix(), 10))
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		reads []string
		left  int
	}{
		{[]string{"/core/6000", "/search/5", "/graphql/0"}, 6000},
		{[]string{"/core/6000", "/core/4999"}, 4999},
		{[]string{"/core/6000", "/none/4999"}, 4999},
	} {
		client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
		var answer struct{}
		for _, path := range tc.reads {
			if err := client.get(t.Context(), path, &answer); err != nil {
				t.Fatalf("after %v, %s: %v", tc.reads, path, err)
			}
		}
		if left := client.budget.remaining; left != tc.left {
			t.Errorf("after %v the core budget has %d left; want %d", tc.reads, left, tc.left)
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

// A request is sent again only when GitHub refused it for a spent budget: 403 or 429 with no call
// left, of the search budget, or of the core budget (X-RateLimit-Resource core, or none named).
// Another resource's refusal, a refusal with calls left (a secondary limit or a permission) and an
// answer with no call left are not, and a client with no budget sends nothing again.
func TestGoalBudgetResendsOnlyARequestRefusedForASpentBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status         int
		resource, left string
		resend         bool
	}{
		{http.StatusForbidden, "search", "0", true},
		{http.StatusTooManyRequests, "search", "0", true},
		{http.StatusForbidden, "core", "0", true},
		{http.StatusTooManyRequests, "core", "0", true},
		{http.StatusForbidden, "", "0", true},
		{http.StatusForbidden, "graphql", "0", false},
		{http.StatusForbidden, "search", "3", false},
		{http.StatusForbidden, "core", "9000", false},
		{http.StatusOK, "search", "0", false},
		{http.StatusOK, "core", "0", false},
	} {
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{}}
		if tc.resource != "" {
			resp.Header.Set("X-RateLimit-Resource", tc.resource)
		}
		resp.Header.Set("X-RateLimit-Remaining", tc.left)
		if resend := (&goalBudget{remaining: -1}).refused(resp); resend != tc.resend {
			t.Errorf("%d of %q with %s left: sent again %t, want %t", tc.status, tc.resource, tc.left, resend, tc.resend)
		}
		if tc.resend && (*goalBudget)(nil).refused(resp) {
			t.Errorf("a client with no budget sends %d of %q again", tc.status, tc.resource)
		}
	}
}

// A budget's reset is the one its response names. A search response that says the search budget
// is spent and names no readable reset holds the next search a minute, GitHub's search window; a
// core response that names none holds the next read, once the core budget is at the floor, an
// hour, GitHub's core window. Neither sends a request into a spent budget.
func TestGoalBudgetReadsEachBudgetsReset(t *testing.T) {
	t.Parallel()
	named := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	for _, tc := range []struct {
		resource, reset string
		window          time.Duration
	}{
		{"search", "", time.Minute},
		{"search", "soon", time.Minute},
		{"core", "", time.Hour},
		{"core", "soon", time.Hour},
		{"search", strconv.FormatInt(named.Unix(), 10), 0},
		{"core", strconv.FormatInt(named.Unix(), 10), 0},
	} {
		headers := http.Header{}
		headers.Set("X-RateLimit-Resource", tc.resource)
		headers.Set("X-RateLimit-Remaining", "0")
		if tc.reset != "" {
			headers.Set("X-RateLimit-Reset", tc.reset)
		}
		b := goalBudget{remaining: -1}
		before := time.Now()
		b.note(headers)
		got := b.searchReset
		if tc.resource == "core" {
			got = b.coreReset
		}
		switch {
		case tc.window == 0 && !got.Equal(named):
			t.Errorf("%s reset %q reads as %v, want %v", tc.resource, tc.reset, got, named)
		case tc.window != 0 && (got.Before(before.Add(tc.window)) || got.After(time.Now().Add(tc.window))):
			t.Errorf("%s reset %q holds until %v, want %s from %v", tc.resource, tc.reset, got, tc.window, before)
		}
	}
}

// A token whose core budget is goalBudgetFloor an hour or less never has calls above the floor, so a
// wait for its reset would never end: the next request is refused at once, naming the limit. A
// limit above the floor holds and goes on (TestGoalBudgetHoldsOnlyAClientThatCarriesIt).
func TestGoalBudgetRefusesATokenWhoseLimitIsAtTheFloor(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4990")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
	var answer struct{}
	if err := client.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := client.get(ctx, "/repos/acme/widgets", &answer)
	if err == nil || !strings.Contains(err.Error(), "5000 calls an hour") || requests.Load() != 1 {
		t.Fatalf("the second read gave %v after %d requests; want a refusal naming the limit of 5000 calls an hour, and no second request", err, requests.Load())
	}
}

// A hold for the core budget's reset can last an hour, so it ends with its context, as a signal
// ends the run: with 4999 left until a reset an hour on, a read whose context ends after 200
// milliseconds returns the context's error at once and sends nothing.
func TestGoalBudgetHoldEndsWithItsContext(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "4999")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}}
	var answer struct{}
	if err := client.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.get(ctx, "/repos/acme/widgets", &answer) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) || requests.Load() != 1 {
			t.Fatalf("the held read gave %v after %d requests; want the context's deadline and no second request", err, requests.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held read did not end with its context")
	}
}

// goalTokenValue matches a token goalTokenScript prints, so a test can show no output or record
// holds one.
var goalTokenValue = regexp.MustCompile(`token-[0-9]`)

// goalTokenScript writes a token command into a temporary directory: each run prints token-N, N
// one more than the run before, which runs reads back.
func goalTokenScript(t *testing.T) (command string, runs func() int) {
	t.Helper()
	dir := t.TempDir()
	script, count := filepath.Join(dir, "token.sh"), filepath.Join(dir, "count")
	body := "n=$(cat \"$1\" 2>/dev/null || echo 0)\nn=$((n + 1))\necho \"$n\" > \"$1\"\necho \"token-$n\"\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return "sh '" + script + "' '" + count + "'", func() int {
		b, _ := os.ReadFile(count)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
}

// goal's --github-token-command gives the GitHub token, since an App installation token lasts an
// hour and a run that waits for the core budget's reset takes hours. The command runs for the first
// token, again after a hold for a reset, and once on a 401, after which the request is sent once
// more with the new token; a second 401 is an error, and no more requests follow it.
func TestGoalTokenCommandRenewsTheToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads int
		// answer is the status and the calls left of the nth request, from 1, which carried token.
		answer func(n int, token string) (int, string)
		sent   []string
		err    string
	}{
		{"a hold", 2, func(n int, _ string) (int, string) {
			if n == 1 {
				return http.StatusOK, "4999"
			}
			return http.StatusOK, "14000"
		}, []string{"token-1", "token-2"}, ""},
		{"a 401", 1, func(_ int, token string) (int, string) {
			if token == "token-1" {
				return http.StatusUnauthorized, "14000"
			}
			return http.StatusOK, "14000"
		}, []string{"token-1", "token-2"}, ""},
		{"a second 401", 1, func(n int, _ string) (int, string) {
			if n <= 3 {
				return http.StatusUnauthorized, "14000"
			}
			return http.StatusOK, "14000"
		}, []string{"token-1", "token-2"}, "HTTP 401"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reset := time.Now().Truncate(time.Second).Add(2 * time.Second)
			var mu sync.Mutex
			var sent []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				sent = append(sent, token)
				status, left := tc.answer(len(sent), token)
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", left)
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			command, _ := goalTokenScript(t)
			client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}, tokenCommand: command}
			if err := client.renewToken(t.Context()); err != nil {
				t.Fatal(err)
			}
			var answer struct{}
			var err error
			for range tc.reads {
				if err = client.get(t.Context(), "/repos/acme/widgets", &answer); err != nil {
					break
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if (err == nil) != (tc.err == "") || (err != nil && (!strings.Contains(err.Error(), tc.err) || goalTokenValue.MatchString(err.Error()))) || !slices.Equal(sent, tc.sent) {
				t.Errorf("requests carried %q and gave %v; want %q and %q", sent, err, tc.sent, tc.err)
			}
		})
	}
}

// A token command that fails, or prints no token, is an error naming its exit alone, never what it
// printed; a client with no token command never renews its token and reads a 401 as an error.
func TestGoalTokenCommandFailsByItsExitAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ command, err string }{
		{"echo secret-out; echo secret-err >&2; exit 3", "--github-token-command exited 3"},
		{"true", "--github-token-command printed no token"},
	} {
		client := apiClient{tokenCommand: tc.command}
		err := client.renewToken(t.Context())
		if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "secret") || client.githubToken != "" {
			t.Errorf("%q gave %v and a token of %d bytes; want %q, naming nothing it printed, and no token", tc.command, err, len(client.githubToken), tc.err)
		}
	}
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL, budget: &goalBudget{remaining: -1}, githubToken: "fixed"}
	var answer struct{}
	if err := client.get(t.Context(), "/repos/acme/widgets", &answer); err == nil || !strings.Contains(err.Error(), "HTTP 401") || requests.Load() != 1 {
		t.Errorf("a client with no token command gave %v after %d requests; want HTTP 401 after 1", err, requests.Load())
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
