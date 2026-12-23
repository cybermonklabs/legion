package githubrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostSendsJSONAndAnswersWithTheStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent struct {
			Ref string `json:"ref"`
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Content-Type") != "application/json" ||
			json.NewDecoder(r.Body).Decode(&sent) != nil {
			http.Error(w, `{"message":"bad request"}`, http.StatusBadRequest)
			return
		}
		if sent.Ref == "refs/heads/taken" {
			http.Error(w, `{"message":"Reference already exists"}`, http.StatusUnprocessableEntity)
			return
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"ref":"` + sent.Ref + `"}`))
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}

	var created struct {
		Ref string `json:"ref"`
	}
	if err := client.Post(context.Background(), "/git/refs", map[string]string{"ref": "refs/heads/new"}, &created); err != nil || created.Ref != "refs/heads/new" {
		t.Fatalf("Post = %+v, %v; want the 201 answer read", created, err)
	}
	err := client.Post(context.Background(), "/git/refs?x=1", map[string]string{"ref": "refs/heads/taken"}, nil)
	var answer *Answer
	if !errors.As(err, &answer) || answer.Method != http.MethodPost || answer.Path != "/git/refs" || answer.Status != http.StatusUnprocessableEntity {
		t.Fatalf("Post of a taken ref = %v, want an *Answer for POST /git/refs with 422", err)
	}
}

func TestGetRawAnswersTheBodyGitHubSentUnderTheRawMediaType(t *testing.T) {
	const file = "# Not JSON\n\n{ a brace and a \"quote\"\n"
	var conditional atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			conditional.Store(true)
		}
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Accept") != rawAccept {
			http.Error(w, `{"message":"bad request"}`, http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/repos/acme/widgets/contents/held.md" || r.URL.Query().Get("ref") != "release/v7.1" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"held"`)
		_, _ = w.Write([]byte(file))
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets", Scope: "implement read acme", ETags: NewETags(1 << 20)}

	for range 2 {
		if got, err := client.GetRaw(context.Background(), "/contents/held.md?ref=release%2Fv7.1"); err != nil || got != file {
			t.Fatalf("GetRaw = %q, %v; want the file's bytes as GitHub sent them", got, err)
		}
	}
	if conditional.Load() {
		t.Fatal("GetRaw sent a conditional GET, want every GET whole")
	}
	_, err := client.GetRaw(context.Background(), "/contents/missing.md?ref=main")
	var answer *Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusNotFound || answer.Path != "/contents/missing.md" {
		t.Fatalf("GetRaw of a missing file = %v, want an *Answer for /contents/missing.md with 404", err)
	}
}

func TestGetRawBoundedStopsAtTheFirstExcessByte(t *testing.T) {
	const exact = "not JSON"
	const missing = `{"message":"No commit found for the ref old"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != rawAccept || r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("raw request had Accept %q and Authorization %q", r.Header.Get("Accept"), r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/at-limit":
			_, _ = io.WriteString(w, exact)
		case "/over-limit", "/broken":
			text := exact
			if r.URL.Path == "/over-limit" {
				text += "!"
			}
			_, _ = io.WriteString(w, text)
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, missing)
		}
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL}
	ctx := context.Background()
	if got, err := client.GetRawBounded(ctx, "/at-limit", int64(len(exact))); got != exact || err != nil {
		t.Fatalf("raw read at the limit = %q, %v; want %q", got, err, exact)
	}
	if got, err := client.GetRawBounded(ctx, "/over-limit", int64(len(exact))); got != "" || !errors.Is(err, ErrRawTooLarge) {
		t.Fatalf("raw read one byte over the limit before a broken tail = %q, %v; want a size error and no text", got, err)
	}
	if got, err := client.GetRawBounded(ctx, "/broken", int64(len(exact))); got != "" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("raw read with a broken tail but no excess byte = %q, %v; want the read error and no text", got, err)
	}
	_, err := client.GetRawBounded(ctx, "/missing?ref=old", int64(len(exact)))
	var answer *Answer
	if !errors.As(err, &answer) || answer.Status != http.StatusNotFound || answer.Path != "/missing" || answer.Body != missing {
		t.Fatalf("raw read of a missing commit = %v; want the full 404 answer", err)
	}
}

func TestRetryAfterNamesTheBudgetALimitSpent(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
	const limited = `{"message":"API rate limit exceeded"}`
	for _, tc := range []struct {
		name        string
		status      int
		headers     map[string]string
		body        string
		budget      Budget
		least, most time.Duration
	}{
		{"a REST core limit", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset, "X-RateLimit-Resource": "core"},
			limited, BudgetCore, 9 * time.Minute, 10 * time.Minute},
		{"a REST limit naming no resource", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset},
			limited, BudgetCore, 9 * time.Minute, 10 * time.Minute},
		{"a secondary limit's 429", http.StatusTooManyRequests, map[string]string{"Retry-After": "17"}, limited, BudgetSecondary, 17 * time.Second, 17 * time.Second},
		{"a secondary limit named by its message", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "4321"},
			`{"message":"You have exceeded a secondary rate limit."}`, BudgetSecondary, time.Minute, time.Minute},
		{"a secondary limit named by its message, with no requests left", http.StatusForbidden,
			map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset, "X-RateLimit-Resource": "core"},
			`{"message":"You have exceeded a secondary rate limit."}`, BudgetSecondary, 9 * time.Minute, 10 * time.Minute},
		{"an installation refused", http.StatusForbidden, nil, `{"message":"Resource not accessible by integration"}`, "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for name, value := range tc.headers {
					w.Header().Set(name, value)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()
			err := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}.Get(context.Background(), "/git/ref/heads/main", nil)
			after, budget := RetryAfter(fmt.Errorf("wrapped: %w", err))
			if budget != tc.budget || after < tc.least || after > tc.most {
				t.Fatalf("RetryAfter(%v) = %s, %q; want %q between %s and %s", err, after, budget, tc.budget, tc.least, tc.most)
			}
		})
	}
	if after, budget := RetryAfter(errors.New("not GitHub's")); after != 0 || budget != "" {
		t.Fatalf("RetryAfter of another error = %s, %q; want no limit", after, budget)
	}
}

func TestGetPagesFollowsNextPagesOnTheAPIsOriginOnly(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			w.Write([]byte(`{"total_count":1,"check_runs":["leaked"]}`))
			return
		}
		w.Write([]byte(`["leaked"]`))
	}))
	defer other.Close()
	var nextHost atomic.Pointer[string]
	var pageTwo atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/rules/branches/main":
			next := *nextHost.Load() + "/repositories/42/rules/branches/main?per_page=100&page=2"
			w.Header().Set("Link", "<"+next+`>; rel="next", <`+next+`>; rel="last"`)
			w.Write([]byte(`["first"]`))
		case "/repositories/42/rules/branches/main":
			if status := int(pageTwo.Load()); status != http.StatusOK {
				http.Error(w, `{"message":"Resource not accessible by integration"}`, status)
				return
			}
			w.Write([]byte(`["second"]`))
		case "/repos/acme/widgets/commits/head/check-runs":
			next := *nextHost.Load() + "/repositories/42/commits/head/check-runs?per_page=100&page=2"
			w.Header().Set("Link", "<"+next+`>; rel="next"`)
			w.Write([]byte(`{"total_count":2,"check_runs":["first"]}`))
		case "/repositories/42/commits/head/check-runs":
			w.Write([]byte(`{"total_count":2,"check_runs":["second"]}`))
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}

	nextHost.Store(&server.URL)
	pageTwo.Store(http.StatusOK)
	if got, err := GetPages[string](context.Background(), client, "/rules/branches/main"); err != nil || !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("GetPages = %v, %v; want both pages", got, err)
	}
	if got, err := GetListPages[string](context.Background(), client, "/commits/head/check-runs", "check_runs"); err != nil || !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("GetListPages = %v, %v; want both pages' check runs", got, err)
	}

	pageTwo.Store(http.StatusForbidden)
	_, err := GetPages[string](context.Background(), client, "/rules/branches/main")
	var answer *Answer
	if !errors.As(err, &answer) || answer.Path != "/repositories/42/rules/branches/main" || answer.Status != http.StatusForbidden {
		t.Fatalf("GetPages with page 2 refused = %v, want an *Answer naming /repositories/42/rules/branches/main with 403", err)
	}

	nextHost.Store(&other.URL)
	got, err := GetPages[string](context.Background(), client, "/rules/branches/main")
	if err == nil || !strings.Contains(err.Error(), other.URL) || got != nil {
		t.Fatalf("GetPages with a next page on another host = %v, %v; want an error naming it and no items", got, err)
	}
	list, err := GetListPages[string](context.Background(), client, "/commits/head/check-runs", "check_runs")
	if err == nil || !strings.Contains(err.Error(), other.URL) || list != nil {
		t.Fatalf("GetListPages with a next page on another host = %v, %v; want an error naming it and no items", list, err)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the other host saw %d requests, want none", n)
	}
}

func TestGetListPagesRefusesAnAnswerWithoutTheField(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets/actions/runs" {
			w.Write([]byte(`{"total_count":1,"workflow_runs":[{"id":37}]}`))
			return
		}
		w.Write([]byte(`{"total_count":0,"message":"no list here"}`))
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}
	type run struct {
		ID int `json:"id"`
	}
	if runs, err := GetListPages[run](context.Background(), client, "/actions/runs", "workflow_runs"); err != nil || len(runs) != 1 || runs[0].ID != 37 {
		t.Fatalf("GetListPages = %+v, %v; want the one run read from workflow_runs", runs, err)
	}
	runs, err := GetListPages[run](context.Background(), client, "/commits/head/check-runs", "check_runs")
	if err == nil || runs != nil || err.Error() != `GitHub answered GET /commits/head/check-runs with no "check_runs" list` {
		t.Fatalf("GetListPages of an answer without the field = %+v, %v; want an error naming check_runs", runs, err)
	}
}

func TestASecondaryRateLimitNamedOnlyByItsMessageIsARateLimit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		limited   bool
		wantAfter time.Duration
	}{
		{name: "a secondary rate limit", body: `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`,
			limited: true, wantAfter: time.Minute},
		{name: "an installation refused", body: `{"message":"Resource not accessible by integration"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Remaining", "4321")
				http.Error(w, tc.body, http.StatusForbidden)
			}))
			defer server.Close()
			client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}

			var answer *Answer
			if err := client.Get(context.Background(), "/collaborators/a-writer/permission", nil); !errors.As(err, &answer) {
				t.Fatalf("Get = %v, want an *Answer", err)
			}
			if answer.RateLimited != tc.limited || answer.RetryAfter != tc.wantAfter {
				t.Fatalf("the 403 = rate limited %v, retry after %s; want %v, %s", answer.RateLimited, answer.RetryAfter, tc.limited, tc.wantAfter)
			}
		})
	}
}

func TestARateLimitsResetFarInTheFutureWaitsNoLongerThanAnHour(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(6*time.Hour).Unix(), 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", reset)
		http.Error(w, `{"message":"rate limited"}`, http.StatusForbidden)
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}

	var answer *Answer
	if err := client.Get(context.Background(), "/collaborators/a-writer/permission", nil); !errors.As(err, &answer) {
		t.Fatalf("Get = %v, want an *Answer", err)
	}
	if !answer.RateLimited || answer.RetryAfter != time.Hour {
		t.Fatalf("a reset six hours out = rate limited %v, retry after %s; want true and an hour's cap", answer.RateLimited, answer.RetryAfter)
	}
}

func TestAnAnswerCarriesTheRateLimitHeadersGitHubSent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "14671")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.Header().Set("X-RateLimit-Resource", "core")
		http.Error(w, `{"message":"API rate limit exceeded for installation ID 7."}`, http.StatusForbidden)
	}))
	defer server.Close()
	client := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}

	var answer *Answer
	if err := client.Get(context.Background(), "", nil); !errors.As(err, &answer) {
		t.Fatalf("Get = %v, want an *Answer", err)
	}
	if answer.RateLimited || answer.RetryAfter != 0 || answer.Budget != "" {
		t.Fatalf("the answer = rate limited %v, retry after %s, budget %q; want no limit", answer.RateLimited, answer.RetryAfter, answer.Budget)
	}
	if want := (LimitHeaders{Limit: "15000", Remaining: "14671", Reset: "1700000000", Resource: "core"}); answer.Limit != want {
		t.Fatalf("the answer's rate-limit headers = %+v, want %+v as GitHub sent them", answer.Limit, want)
	}
}

func TestLimitSaysWhichLimitAnAnswerIs(t *testing.T) {
	now := time.Date(2026, 11, 15, 16, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	const (
		secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		hyphen    = `{"message":"You have exceeded a secondary rate-limit. Please wait a few minutes before you try again."}`
		abuse     = `{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}`
	)
	for _, tc := range []struct {
		name    string
		status  int
		headers map[string]string
		body    string
		limited bool
		budget  Budget
		wait    time.Duration
	}{
		{name: "a 429 with nothing else", status: http.StatusTooManyRequests, body: `{"message":"invented"}`,
			limited: true, budget: BudgetSecondary, wait: time.Minute},
		{name: "a 429 with no requests left and a reset is the core limit", status: http.StatusTooManyRequests,
			headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset},
			body:    `{"message":"invented"}`, limited: true, budget: BudgetCore, wait: 10 * time.Minute},
		{name: "a 403 with no requests left and a reset", status: http.StatusForbidden,
			headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset, "X-RateLimit-Resource": "core"},
			body:    `{"message":"API rate limit exceeded for installation ID 1."}`, limited: true, budget: BudgetCore, wait: 10 * time.Minute},
		{name: "a 403 with a Retry-After", status: http.StatusForbidden, headers: map[string]string{"Retry-After": "30"},
			body: `{"message":"invented"}`, limited: true, budget: BudgetSecondary, wait: 30 * time.Second},
		{name: "a 403 with requests left, naming the secondary limit", status: http.StatusForbidden,
			headers: map[string]string{"X-RateLimit-Remaining": "21", "X-RateLimit-Reset": reset},
			body:    secondary, limited: true, budget: BudgetSecondary, wait: time.Minute},
		{name: "a 403 naming the secondary rate-limit, with a hyphen and no headers", status: http.StatusForbidden,
			body: hyphen, limited: true, budget: BudgetSecondary, wait: time.Minute},
		{name: "a 403 naming the abuse detection mechanism", status: http.StatusForbidden,
			body: abuse, limited: true, budget: BudgetSecondary, wait: time.Minute},
		{name: "a 403 that is no limit", status: http.StatusForbidden,
			headers: map[string]string{"X-RateLimit-Remaining": "4321", "X-RateLimit-Reset": reset},
			body:    `{"message":"Resource not accessible by integration"}`},
		{name: "a 403 naming the secondary limit with no requests left and no Retry-After is the secondary limit", status: http.StatusForbidden,
			headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset},
			body:    secondary, limited: true, budget: BudgetSecondary, wait: 10 * time.Minute},
		{name: "a 403 naming the secondary rate-limit, with a hyphen, with no requests left and no Retry-After", status: http.StatusForbidden,
			headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset},
			body:    hyphen, limited: true, budget: BudgetSecondary, wait: 10 * time.Minute},
		{name: "a 429 naming the secondary limit with no requests left and no Retry-After", status: http.StatusTooManyRequests,
			headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset, "X-RateLimit-Resource": "core"},
			body:    secondary, limited: true, budget: BudgetSecondary, wait: 10 * time.Minute},
		{name: "a Retry-After past what a duration holds", status: http.StatusForbidden,
			headers: map[string]string{"Retry-After": "9223372037"}, body: `{"message":"invented"}`,
			limited: true, budget: BudgetSecondary, wait: maxRetryAfter},
		{name: "a Retry-After past an int64", status: http.StatusForbidden,
			headers: map[string]string{"Retry-After": "99999999999999999999"}, body: `{"message":"invented"}`,
			limited: true, budget: BudgetSecondary, wait: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := &http.Response{StatusCode: tc.status, Header: http.Header{}}
			for name, value := range tc.headers {
				response.Header.Set(name, value)
			}
			if limited, budget := Limit(response, []byte(tc.body)); limited != tc.limited || budget != tc.budget {
				t.Errorf("Limit = %v, %q; want %v, %q", limited, budget, tc.limited, tc.budget)
			}
			if wait := retryAfter(response, []byte(tc.body), now); wait != tc.wait {
				t.Errorf("the wait = %s, want %s", wait, tc.wait)
			}
		})
	}
}

func TestATimeoutAndAnAnswerAreReadFromGitHubsAnswer(t *testing.T) {
	timedOut := &Answer{Method: http.MethodPost, Path: "/graphql", Status: http.StatusBadGateway,
		Body: `{"message":"We couldn't respond to your request in time. Sorry about that. Please try resubmitting your request and contact us if the problem persists."}`}
	for _, tc := range []struct {
		name     string
		err      error
		timeout  bool
		answered bool
	}{
		{"no error", nil, false, true},
		{"GitHub's timeout", timedOut, true, true},
		{"GitHub's timeout, wrapped", fmt.Errorf("read pull requests [86 87] of acme/widgets: %w", timedOut), true, true},
		{"a 502 of another body", &Answer{Method: http.MethodPost, Path: "/graphql", Status: http.StatusBadGateway, Body: `{"message":"Server Error"}`}, false, true},
		{"GraphQL errors, wrapped", fmt.Errorf("query: %w", GraphQLErrors{{Type: "NOT_FOUND", Message: "Could not resolve to a PullRequest with the number of 87."}}), false, true},
		{"the words outside an answer", errors.New("we couldn't respond to your request in time"), false, false},
		{"a deadline", fmt.Errorf("post: %w", context.DeadlineExceeded), false, false},
	} {
		if got := NamesTimeout(tc.err); got != tc.timeout {
			t.Errorf("%s: NamesTimeout = %t, want %t", tc.name, got, tc.timeout)
		}
		if got := Answered(tc.err); got != tc.answered {
			t.Errorf("%s: Answered = %t, want %t", tc.name, got, tc.answered)
		}
	}
}

// WindowLimit names the window of GitHub's primary rate limit an error carries, wrapped or not: an
// *Answer that is a rate limit, not the secondary one, with no request left, that names its window
// by X-RateLimit-Resource and X-RateLimit-Reset. GitHub keeps several windows of one
// installation's counter at once, so that window is the one that refused. A secondary limit that
// happens to meet a spent counter names those headers too, and its body names the secondary limit:
// it is no window's limit. Nor is a 403 that is no limit, nor an error that is no answer of GitHub's.
func TestWindowLimit(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute).Truncate(time.Second)
	spent := map[string]string{"X-RateLimit-Limit": "5000", "X-RateLimit-Used": "5000", "X-RateLimit-Remaining": "0",
		"X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10), "X-RateLimit-Resource": "core"}
	for _, tc := range []struct {
		name    string
		headers map[string]string
		body    string
		window  bool
	}{
		{"GitHub's primary refusal", spent, `{"message":"API rate limit exceeded for installation ID 7."}`, true},
		{"a secondary refusal that meets a spent counter", spent,
			`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, false},
		{"a 403 that is no limit", map[string]string{"X-RateLimit-Limit": "5000", "X-RateLimit-Used": "679", "X-RateLimit-Remaining": "4321",
			"X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10), "X-RateLimit-Resource": "core"}, `{"message":"Resource not accessible by integration"}`, false},
		{"a primary refusal whose reset is no time", map[string]string{"X-RateLimit-Limit": "5000", "X-RateLimit-Used": "5000",
			"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "0", "X-RateLimit-Resource": "core"},
			`{"message":"API rate limit exceeded for installation ID 7."}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for name, value := range tc.headers {
					w.Header().Set(name, value)
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			err := Client{Token: "token", API: server.URL + "/repos/acme/widgets"}.Get(context.Background(), "/issues/7", nil)
			resource, at, ok := WindowLimit(fmt.Errorf("wrapped: %w", err))
			if tc.window && (!ok || resource != "core" || !at.Equal(reset)) {
				t.Fatalf("WindowLimit(%v) = %q, %s, %t; want core, %s, true", err, resource, at, ok, reset)
			}
			if !tc.window && (ok || resource != "" || !at.IsZero()) {
				t.Fatalf("WindowLimit(%v) = %q, %s, %t; want no window", err, resource, at, ok)
			}
		})
	}
	if resource, at, ok := WindowLimit(errors.New("not GitHub's")); ok || resource != "" || !at.IsZero() {
		t.Fatalf("WindowLimit of another error = %q, %s, %t; want no window", resource, at, ok)
	}
}
