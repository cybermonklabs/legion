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

	"github.com/sjawhar/envoy/clock"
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
	matching := []workflowRun{}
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
		next := *r.URL
		q := next.Query()
		q.Set("page", strconv.Itoa(page+1))
		next.RawQuery = q.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<http://%s%s>; rel="next"`, r.Host, next.RequestURI()))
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
			_, err := client.goalRunSlice(t.Context(), "acme/widgets", "ci.yaml", "merge_group", start, start.Add(24*time.Hour))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, err)
			}
		})
	}
}

func TestGoalRunsListTheBotsPushRuns(t *testing.T) {
	t.Parallel()
	const workflow = "verify-repository.yml"
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	staging := "automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"
	runs := []workflowRun{
		{ID: 1, Event: "push", HeadBranch: staging, CreatedAt: at},
		{ID: 2, Event: "push", HeadBranch: "feature", CreatedAt: at},
		{ID: 3, Event: "workflow_dispatch", HeadBranch: staging, CreatedAt: at},
		{ID: 4, Event: "merge_group", HeadBranch: "gh-readonly-queue/main/pr-1-abc", CreatedAt: at},
	}
	for i := range runs {
		runs[i].Path = ".github/workflows/" + workflow
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/verify-repository.yml/runs" {
			t.Errorf("requested %s, want the configured workflow", r.URL)
			http.NotFound(w, r)
			return
		}
		serveCappedGoalRuns(t, w, r, runs)
	}))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL}
	got, err := client.goalRuns(t.Context(), "acme/widgets", workflow, at.Add(-time.Hour), at.Add(time.Hour))
	ids := []int64{}
	for _, run := range got {
		ids = append(ids, run.ID)
	}
	if err != nil || fmt.Sprint(ids) != "[1 4]" {
		t.Fatalf("goal runs = %v, %v; want the staging push run 1 and the merge group run 4", ids, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestGoalJudgesAWindowOfStagingPushRunsAlone(t *testing.T) {
	t.Parallel()
	at := goalAt(time.Hour)
	staging := func(n int) string { return fmt.Sprintf("automation/merge-bot/019b0234-1234-7000-8000-%012d/1", n) }
	runs := []workflowRun{
		{ID: 1, Event: "push", HeadBranch: staging(1), Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: at},
		{ID: 2, Event: "push", HeadBranch: staging(2), Attempt: 1, Status: "completed", Conclusion: "cancelled", CreatedAt: at},
		{ID: 3, Event: "push", HeadBranch: staging(3), Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: at.Add(24 * time.Hour)},
		{ID: 4, Event: "push", HeadBranch: staging(4), Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: at.Add(48 * time.Hour)},
		{ID: 5, Event: "push", HeadBranch: "feature", Attempt: 1, Status: "completed", Conclusion: "cancelled", CreatedAt: at},
	}
	for i := range runs {
		runs[i].Path = ".github/workflows/ci.yaml"
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveCappedGoalRuns(t, w, r, runs) }))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL}
	got, err := client.goalRuns(t.Context(), "acme/widgets", "ci.yaml", goalWeekStart, goalWeekStart.Add(7*24*time.Hour))
	ids := []int64{}
	for _, run := range got {
		ids = append(ids, run.ID)
	}
	if err != nil || !slices.Equal(ids, []int64{1, 2, 3, 4}) {
		t.Fatalf("group runs %v, %v; want the four staging push runs 1-4", ids, err)
	}
	r := newGoalBuild().pr(1, 1, goalAt(-time.Hour), goalAt(2*time.Hour)).group("ready", goalAt(time.Hour), goalIn(1)).record()
	r.Runs = got
	report := goalReport(r)
	if want := "group runs cancelled: 1 of 4 (25.0%)"; !strings.Contains(report, want) {
		t.Errorf("the report omits %q:\n%s", want, report)
	}
	if strings.Contains(report, "group runs cancelled (at least") {
		t.Errorf("the report judges the cancelled share, which v155 only reports:\n%s", report)
	}
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestGoalWaitHoldsAResetAlreadyPastASecond(t *testing.T) {
	t.Parallel()
	start := time.Now()
	if err := goalWait(t.Context(), clock.Real(), start.Add(-10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < time.Second {
		t.Errorf("a reset 10 seconds past held %v; want a second", waited)
	}
}

type goalSearchBudget struct {
	mu      sync.Mutex
	clock   clock.Clock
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

func (b *goalSearchBudget) fresh() {
	b.set(30, cmp.Or(b.clock, clock.Real()).Now().Add(time.Minute), false)
}

func (b *goalSearchBudget) refusals() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refused
}

func (b *goalSearchBudget) serve(w http.ResponseWriter) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := cmp.Or(b.clock, clock.Real())
	if !c.Now().Before(b.reset.Add(b.late)) {
		b.left, b.reset = 30, c.Now().Add(time.Minute)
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

func TestGoalBudgetNotesOnlyTheCoreBudget(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

var goalTokenValue = regexp.MustCompile(`token-[0-9]`)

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

// If this test fails because it is brittle, delete it.
func TestGoalTokenCommandRenewsTheToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reads  int
		answer func(n int, token string) (int, string)
		aged   bool
		sent   []string
		err    string
	}{
		{"its renewal time", 2, func(int, string) (int, string) { return http.StatusOK, "14000" }, true, []string{"token-1", "token-2"}, ""},
		{"a hold", 2, func(n int, _ string) (int, string) {
			if n == 1 {
				return http.StatusOK, "4999"
			}
			return http.StatusOK, "14000"
		}, false, []string{"token-1", "token-2"}, ""},
		{"a 401", 1, func(_ int, token string) (int, string) {
			if token == "token-1" {
				return http.StatusUnauthorized, "14000"
			}
			return http.StatusOK, "14000"
		}, false, []string{"token-1", "token-2"}, ""},
		{"a second 401", 1, func(n int, _ string) (int, string) {
			if n <= 3 {
				return http.StatusUnauthorized, "14000"
			}
			return http.StatusOK, "14000"
		}, false, []string{"token-1", "token-2"}, "HTTP 401"},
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
			for i := range tc.reads {
				if i == 1 && tc.aged {
					client.tokenRenewAt = time.Now()
				}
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

// If this test fails because it is brittle, delete it.
func TestGoalPullStackReadsGraphQLsStackObject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answer string
		want         *goalStack
		err          string
	}{
		{"in no stack", `{"data":{"repository":{"pullRequest":{"stack":null}}}}`, nil, ""},
		{"a layer of stack 41 on main", `{"data":{"repository":{"pullRequest":{"stack":{"number":41,"baseRefName":"main"}}}}}`, &goalStack{Number: 41, Trunk: "main"}, ""},
		{"a stack with no trunk", `{"data":{"repository":{"pullRequest":{"stack":{"number":41,"baseRefName":""}}}}}`, nil, "a stack of #4 with no trunk"},
		{"no pull request", `{"data":{"repository":{"pullRequest":null}}}`, nil, "no pull request #4"},
		{"an error answer", `{"errors":[{"message":"Something went wrong"}]}`, nil, "incomplete response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Query     string `json:"query"`
					Variables map[string]any
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.URL.Path != "/graphql" || !strings.Contains(request.Query, "stack{number baseRefName}") ||
					request.Variables["owner"] != "acme" || request.Variables["name"] != "widgets" || request.Variables["number"] != float64(4) {
					t.Errorf("request %s %+v (%v); want the GraphQL stack of acme/widgets#4", r.URL, request, err)
				}
				_, _ = fmt.Fprint(w, tc.answer)
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			stack, err := client.pullStack(t.Context(), "acme/widgets", 4)
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) || (stack == nil) != (tc.want == nil) || stack != nil && *stack != *tc.want {
				t.Errorf("stack %+v and %v; want %+v and %q", stack, err, tc.want, tc.err)
			}
		})
	}
}

// The goal reads, once for each branch, every pull request based on the base branch of an unmerged
// pull request in no GitHub stack whose base is not main, and keeps those open at some time in the
// window. A listed pull request on another base fails the read.
func TestGoalRecordsThePullRequestsBasedOnTheBranchOfEachUnmergedLayer(t *testing.T) {
	t.Parallel()
	const h = time.Hour
	from := goalWeekStart
	at := func(d time.Duration) string { return from.Add(d).Format(time.RFC3339) }
	row := func(number int, base, created, closed string) map[string]any {
		r := map[string]any{"number": number, "created_at": created, "closed_at": nil, "base": map[string]string{"ref": base}}
		if closed != "" {
			r["closed_at"] = closed
		}
		return r
	}
	feature := []map[string]any{row(1, "feature", at(-h), ""), row(2, "feature", at(-2*h), at(25*h)), row(7, "feature", at(25*h), ""),
		row(8, "feature", at(-3*h), at(0)), row(9, "feature", at(-3*h), at(h))}
	closedLate, closedIn := from.Add(25*h), from.Add(h)
	for _, tc := range []struct {
		name  string
		lists map[string][]map[string]any
		want  []goalBase
		err   string
	}{
		{"the branches of open layers", map[string][]map[string]any{"feature": feature, "legion/ACME-6": {}},
			[]goalBase{{Branch: "feature", PullRequests: []goalBasedPull{{Number: 1, CreatedAt: from.Add(-h)}, {Number: 2, CreatedAt: from.Add(-2 * h), ClosedAt: &closedLate},
				{Number: 9, CreatedAt: from.Add(-3 * h), ClosedAt: &closedIn}}}, {Branch: "legion/ACME-6", PullRequests: []goalBasedPull{}}}, ""},
		{"a listed pull request on another base", map[string][]map[string]any{"feature": {row(1, "other", at(-h), "")}, "legion/ACME-6": {}},
			nil, `GitHub lists #1 among the pull requests based on feature, and its base is "other"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merged := from.Add(h)
			r := &goalRecord{From: from, Days: 1, Branch: goalMainBranch, PullRequests: []pullRequest{
				{Number: 1, Base: "feature", StackRead: true}, {Number: 2, Base: "feature", StackRead: true},
				{Number: 3, Base: "merged-into", StackRead: true, MergedAt: &merged}, {Number: 4, Base: "stacked", StackRead: true, Stack: &goalStack{Number: 40, Trunk: "main"}},
				{Number: 5, Base: "main"}, {Number: 6, Base: "legion/ACME-6", StackRead: true}, {Number: 10, Base: "unread"},
			}}
			var mu sync.Mutex
			var read []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				q := req.URL.Query()
				list, ok := tc.lists[q.Get("base")]
				if req.URL.Path != "/repos/acme/widgets/pulls" || q.Get("state") != "all" || !ok {
					t.Errorf("request %s; want the pull requests of acme/widgets of every state based on feature or legion/ACME-6", req.URL)
					http.NotFound(w, req)
					return
				}
				mu.Lock()
				read = append(read, q.Get("base"))
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(list)
			}))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			err := client.readGoalBases(t.Context(), "acme/widgets", r)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("read bases %+v and %v; want %q", r.Bases, err, tc.err)
				}
				return
			}
			got, _ := json.Marshal(r.Bases)
			want, _ := json.Marshal(tc.want)
			if err != nil || string(got) != string(want) || !slices.Equal(read, []string{"feature", "legion/ACME-6"}) {
				t.Fatalf("read bases %s and %v after reading %v; want %s after reading feature and legion/ACME-6 once each", got, err, read, want)
			}
		})
	}
}
