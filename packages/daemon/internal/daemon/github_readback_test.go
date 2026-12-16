package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghanswer"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// readBackGitHub is GitHub's REST API as the read-backs see it: each path answers as its route
// says, a path no route names answers 404, and a request whose token is not the implement App's on
// the path's owner (readBackTokens) answers 401. Every answer names GitHub's core counter, so a
// rate counter on the process's transport counts it, and every request is recorded as its method
// and URI.
type readBackGitHub struct {
	url    string
	reset  string
	routes map[string]http.HandlerFunc

	mu    sync.Mutex
	asked []string
	used  int
}

func newReadBackGitHub(t *testing.T, routes map[string]http.HandlerFunc) *readBackGitHub {
	t.Helper()
	g := &readBackGitHub{routes: routes, reset: strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)}
	server := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func (g *readBackGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.used++
	used := g.used
	g.asked = append(g.asked, r.Method+" "+r.URL.RequestURI())
	g.mu.Unlock()
	w.Header().Set("X-RateLimit-Resource", githubrate.Core)
	w.Header().Set("X-RateLimit-Limit", "15000")
	w.Header().Set("X-RateLimit-Used", strconv.Itoa(used))
	w.Header().Set("X-RateLimit-Reset", g.reset)
	owner, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer implement-"+owner+"-") {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	route, ok := g.routes[r.URL.Path]
	if !ok {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	route(w, r)
}

// requests is every request g was sent, in order.
func (g *readBackGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked)
}

// readBackTokens mints the implement App's token on each owner as implement-<owner>-<n>, n being
// how many times the owner's lease was dropped (Forget), and refuses the review App as not
// installed. It records each mint as its role, owner and the caller kind of its context.
type readBackTokens struct {
	mu        sync.Mutex
	minted    []string
	forgot    []string
	forgotten map[string]int
}

func (t *readBackTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.minted = append(t.minted, string(role)+" "+owner+" "+githubrate.CallerOf(ctx))
	if role != appauth.Implement {
		return appauth.Lease{}, fmt.Errorf("%w: %s on %s", appauth.ErrNotInstalled, role, owner)
	}
	return appauth.Lease{Token: fmt.Sprintf("implement-%s-%d", owner, t.forgotten[owner]), ExpiresAt: time.Now().Add(time.Hour), Minted: time.Now()}, nil
}

func (t *readBackTokens) ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("a read-back mints the App's write token, never its read token")
}

func (t *readBackTokens) Forget(role appauth.AppRole, owner string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.forgot = append(t.forgot, string(role)+" "+owner)
	if t.forgotten == nil {
		t.forgotten = map[string]int{}
	}
	t.forgotten[owner]++
}

func (t *readBackTokens) mints() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.minted)
}

func (t *readBackTokens) forgets() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.forgot)
}

// readBackRuntime is a runtime whose read-backs read github, with conditional reads and the
// default branches of its repositories read from github too.
func readBackRuntime(github *readBackGitHub) (*workflowRuntime, *readBackTokens) {
	tokens := &readBackTokens{}
	w := &workflowRuntime{tokens: tokens, forget: tokens, githubAPI: github.url, log: quietLogger(), etags: githubrest.NewETags(etagBytes)}
	w.defaultBranches = newDefaultBranches(tokens, nil, github.url, time.Hour, time.Now)
	return w, tokens
}

// readBackSHA is the commit whose checks the stand-in holds.
const readBackSHA = "c0ffee"

const (
	readBackPullJSON = `{"number":7,"state":"closed","merged":true,"merge_commit_sha":"m3rg3","merged_at":"2026-12-01T10:00:00Z",` +
		`"head":{"ref":"legion/LEGION-7","sha":"h3ad"},"base":{"ref":"main","sha":"b4se"}}`
	readBackRunJSON = `{"id":555,"run_attempt":2,"path":".github/workflows/deploy.yaml","event":"push","status":"completed",` +
		`"conclusion":"failure","head_branch":"main","updated_at":"2026-12-01T11:00:00Z",` +
		`"repository":{"full_name":"acme/widgets"},"head_repository":{"full_name":"a-fork/widgets"}}`
	readBackReviewBody = "Approved, the whole of it\n\n<!-- legion: {\"session\":\"ses-reviewer\",\"phase\":\"review\"} -->"
)

// readBackReviewJSON is review 11 as GitHub answers it, on the pull request pullRequestURL names.
func readBackReviewJSON(pullRequestURL string) string {
	return `{"id":11,"user":{"login":"a-writer"},"body":` + strconv.Quote(readBackReviewBody) + `,"state":"APPROVED",` +
		`"commit_id":"h3ad","submitted_at":"2026-12-01T09:00:00Z","pull_request_url":"` + pullRequestURL + `"}`
}

// readBackRoutes is acme/widgets as the stand-in holds it: pull request 7, merged, with review 11;
// commit c0ffee's check runs, check suites and statuses, two pages of each; attempt 2 of run 555;
// and the repository itself, whose default branch is trunk.
func readBackRoutes() map[string]http.HandlerFunc {
	commit := "/repos/acme/widgets/commits/" + readBackSHA
	return map[string]http.HandlerFunc{
		"/repos/acme/widgets/pulls/7":            readBackAnswer(readBackPullJSON),
		"/repos/acme/widgets/pulls/7/reviews/11": readBackAnswer(readBackReviewJSON("https://api.github.com/repos/acme/widgets/pulls/7")),
		commit + "/check-runs": readBackPages(
			`{"total_count":3,"check_runs":[{"id":101,"name":"unit","status":"completed","conclusion":"success"},`+
				`{"id":102,"name":"lint","status":"in_progress","conclusion":null}]}`,
			`{"total_count":3,"check_runs":[{"id":103,"name":"e2e","status":"completed","conclusion":"failure"}]}`),
		commit + "/check-suites": readBackPages(
			`{"total_count":2,"check_suites":[{"id":201,"app":{"id":15368},"status":"completed","conclusion":"success",`+
				`"pull_requests":[{"number":7},{"number":8}]}]}`,
			`{"total_count":2,"check_suites":[{"id":202,"app":{"id":99},"status":"queued","conclusion":null,"pull_requests":[]}]}`),
		commit + "/statuses": readBackPages(
			`[{"context":"deploy","state":"success","created_at":"2026-12-01T08:30:00Z"}]`,
			`[{"context":"deploy","state":"pending","created_at":"2026-12-01T08:00:00Z"}]`),
		"/repos/acme/widgets/actions/runs/555/attempts/2": readBackAnswer(readBackRunJSON),
		"/repos/acme/widgets/actions/runs/555":            readBackAnswer(readBackRunJSON),
		"/repos/acme/widgets":                             readBackAnswer(`{"full_name":"acme/widgets","default_branch":"trunk"}`),
	}
}

// What readBackRoutes holds, as each read-back answers it.
var (
	readBackPullWant = ghanswer.PullRequest{State: "closed", Merged: true, MergeCommitSHA: "m3rg3", HeadSHA: "h3ad", Base: "main",
		MergedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	readBackReviewWant = ghanswer.Review{State: "APPROVED", CommitID: "h3ad", Author: "a-writer", Body: readBackReviewBody,
		SubmittedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	readBackChecksWant = ghanswer.Checks{
		Runs: []ghanswer.CheckRun{{Name: "unit", ID: 101, Status: "completed", Conclusion: "success"},
			{Name: "lint", ID: 102, Status: "in_progress"}, {Name: "e2e", ID: 103, Status: "completed", Conclusion: "failure"}},
		Suites: []ghanswer.CheckSuite{{ID: 201, AppID: 15368, Status: "completed", Conclusion: "success", PullRequests: 2},
			{ID: 202, AppID: 99, Status: "queued"}},
		Statuses: []ghanswer.CommitStatus{{Context: "deploy", State: "success", CreatedAt: time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)},
			{Context: "deploy", State: "pending", CreatedAt: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}},
	}
	readBackRunWant = ghanswer.WorkflowRun{Repository: "acme/widgets", HeadRepository: "a-fork/widgets", Path: ".github/workflows/deploy.yaml",
		Event: "push", Status: "completed", Conclusion: "failure", HeadBranch: "main", DefaultBranch: "trunk", Attempt: 2,
		UpdatedAt: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)}
)

func readBackAnswer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}
}

func readBackRefusal(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, body, status)
	}
}

// readBackPages answers first, with a Link to the same URL at page=2, and second at page=2.
func readBackPages(first, second string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			_, _ = io.WriteString(w, second)
			return
		}
		query := r.URL.Query()
		query.Set("page", "2")
		next := url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: query.Encode()}
		w.Header().Set("Link", "<"+next.String()+`>; rel="next"`)
		_, _ = io.WriteString(w, first)
	}
}

// readBackLimit is GitHub's primary rate limit: a 403 that leaves no call until a reset after
// from now.
func readBackLimit(after time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(after).Unix(), 10))
		http.Error(w, `{"message":"API rate limit exceeded for installation ID 1"}`, http.StatusForbidden)
	}
}

// readBackRead is one read-back made against readBackRoutes: path is the route whose answer
// decides it, commit whether it reads a commit, and read makes it and answers found.
type readBackRead struct {
	name   string
	path   string
	commit bool
	read   func(context.Context, intake.GitHubReader) (bool, error)
}

func readBackReads() []readBackRead {
	commit := "/repos/acme/widgets/commits/" + readBackSHA
	checks := func(ctx context.Context, github intake.GitHubReader) (bool, error) {
		_, found, err := github.Checks(ctx, "acme/widgets", readBackSHA)
		return found, err
	}
	return []readBackRead{
		{name: "a merge's pull request", path: "/repos/acme/widgets/pulls/7", read: func(ctx context.Context, github intake.GitHubReader) (bool, error) {
			_, found, err := github.PullRequest(ctx, "acme/widgets", 7)
			return found, err
		}},
		{name: "a review", path: "/repos/acme/widgets/pulls/7/reviews/11", read: func(ctx context.Context, github intake.GitHubReader) (bool, error) {
			_, found, err := github.Review(ctx, "acme/widgets", 7, 11)
			return found, err
		}},
		{name: "a commit's check runs", path: commit + "/check-runs", commit: true, read: checks},
		{name: "a commit's check suites", path: commit + "/check-suites", commit: true, read: checks},
		{name: "a commit's statuses", path: commit + "/statuses", commit: true, read: checks},
		{name: "a run's attempt", path: "/repos/acme/widgets/actions/runs/555/attempts/2", read: func(ctx context.Context, github intake.GitHubReader) (bool, error) {
			_, found, err := github.WorkflowRun(ctx, "acme/widgets", 555, 2)
			return found, err
		}},
	}
}

func TestEachGitHubReadBackReadsItsRoutesAndAnswersGitHubsJSON(t *testing.T) {
	t.Parallel()
	commit := "GET /repos/acme/widgets/commits/" + readBackSHA
	run := func(attempt int) func(context.Context, intake.GitHubReader) (any, bool, error) {
		return func(ctx context.Context, github intake.GitHubReader) (any, bool, error) {
			return github.WorkflowRun(ctx, "acme/widgets", 555, attempt)
		}
	}
	for _, tc := range []struct {
		name   string
		read   func(context.Context, intake.GitHubReader) (any, bool, error)
		want   any
		asked  []string
		caller string
	}{
		{name: "a merge's pull request", read: func(ctx context.Context, github intake.GitHubReader) (any, bool, error) {
			return github.PullRequest(ctx, "acme/widgets", 7)
		}, want: readBackPullWant, asked: []string{"GET /repos/acme/widgets/pulls/7"}, caller: "merge_readback"},
		{name: "a review", read: func(ctx context.Context, github intake.GitHubReader) (any, bool, error) {
			return github.Review(ctx, "acme/widgets", 7, 11)
		}, want: readBackReviewWant, asked: []string{"GET /repos/acme/widgets/pulls/7/reviews/11"}, caller: "review_readback"},
		{name: "a commit's checks, every page of its three lists", read: func(ctx context.Context, github intake.GitHubReader) (any, bool, error) {
			return github.Checks(ctx, "acme/widgets", readBackSHA)
		}, want: readBackChecksWant, asked: []string{
			commit + "/check-runs?filter=all&per_page=100", commit + "/check-runs?filter=all&page=2&per_page=100",
			commit + "/check-suites?per_page=100", commit + "/check-suites?page=2&per_page=100",
			commit + "/statuses?per_page=100", commit + "/statuses?page=2&per_page=100",
		}, caller: "checks_readback"},
		{name: "an attempt of a workflow run, with its repository's default branch", read: run(2), want: readBackRunWant,
			asked: []string{"GET /repos/acme/widgets/actions/runs/555/attempts/2", "GET /repos/acme/widgets"}, caller: "watched_run_readback"},
		{name: "a workflow run whose delivery names no attempt", read: run(0), want: readBackRunWant,
			asked: []string{"GET /repos/acme/widgets/actions/runs/555", "GET /repos/acme/widgets"}, caller: "watched_run_readback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newReadBackGitHub(t, readBackRoutes())
			w, tokens := readBackRuntime(github)

			got, found, err := tc.read(t.Context(), w.githubReadBack())

			if err != nil || !found {
				t.Fatalf("the read-back = found %v, %v; want GitHub's answer found", found, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the read-back answered %#v, want %#v: a field read from the wrong place in GitHub's JSON, or a page of a list not followed, fails here", got, tc.want)
			}
			if asked := github.requests(); !slices.Equal(asked, tc.asked) {
				t.Errorf("GitHub was asked %q, want %q: another route or query, a page not followed, or a default branch read for a run GitHub does not hold fails here", asked, tc.asked)
			}
			if minted := tokens.mints(); len(minted) == 0 || minted[0] != "implement acme "+tc.caller {
				t.Errorf("mints = %q, want the first the implement App's on acme under the caller kind %s: a read-back minted as the review App, or untagged, fails here", minted, tc.caller)
			}
		})
	}
}

// A watched run's default branch is GitHub's answer now, never one the runtime kept: a branch kept
// from before a change of the default would turn a real failure on the new default away, or alert
// on a branch that is no longer the default, and the alert's message is acknowledged either way, so
// no later read recovers it. The runtime keeps trunk from an earlier read; the run ran on main,
// which GitHub now names the default, at the first read or, where GitHub refuses the first read's
// token, at the read made with a fresh one. Control: answer the kept branch (WorkflowRun reading
// defaultBranches.Named), and the run reads as off its default branch.
func TestAWatchedRunsDefaultBranchIsGitHubsAnswerNow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		refuse    bool
		wantReads int32
		wantForgo []string
	}{
		{name: "GitHub answers the read", wantReads: 2},
		{name: "GitHub refuses the first read's token", refuse: true, wantReads: 3, wantForgo: []string{"implement acme"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			routes := readBackRoutes()
			routes["/repos/acme/widgets"] = func(w http.ResponseWriter, _ *http.Request) {
				switch n := reads.Add(1); {
				case n == 1:
					_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"trunk"}`))
				case n == 2 && tc.refuse:
					http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				default:
					_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main"}`))
				}
			}
			github := newReadBackGitHub(t, routes)
			w, tokens := readBackRuntime(github)
			if kept, err := w.defaultBranches.Named(t.Context(), ghrepo.MustParse("acme/widgets")); err != nil || kept.DefaultBranch != "trunk" {
				t.Fatalf("the earlier read kept %+v, %v; want trunk kept", kept, err)
			}

			run, found, err := w.githubReadBack().WorkflowRun(t.Context(), "acme/widgets", 555, 2)

			if err != nil || !found || run.DefaultBranch != "main" || run.HeadBranch != "main" {
				t.Fatalf("the run read back = %+v, found %v, %v; want it found on GitHub's default branch now, main", run, found, err)
			}
			if got := reads.Load(); got != tc.wantReads {
				t.Errorf("the repository was read %d times, want %d", got, tc.wantReads)
			}
			if forgot := tokens.forgets(); !slices.Equal(forgot, tc.wantForgo) {
				t.Errorf("leases dropped = %q, want %q", forgot, tc.wantForgo)
			}
		})
	}
}

func TestAGitHubReadBackOfWhatGitHubDoesNotHoldIsNotFoundWithNoError(t *testing.T) {
	t.Parallel()
	for _, read := range readBackReads() {
		for _, status := range []int{http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity} {
			t.Run(fmt.Sprintf("%s answered %d", read.name, status), func(t *testing.T) {
				t.Parallel()
				routes := readBackRoutes()
				routes[read.path] = readBackRefusal(status, `{"message":"No commit found"}`)
				github := newReadBackGitHub(t, routes)
				w, _ := readBackRuntime(github)

				found, err := read.read(t.Context(), w.githubReadBack())

				if status != http.StatusUnprocessableEntity || read.commit {
					if found || err != nil {
						t.Fatalf("the read-back = found %v, %v; want not found and no error: a %d read as an error leaves a forged delivery naked forever, read as found applies it", found, err, status)
					}
				} else if found || !githubAnswered(err, status) {
					t.Fatalf("the read-back = found %v, %v; want GitHub's 422 returned as an error: only a commit's read takes a 422 as no such commit", found, err)
				}
				if slices.Contains(github.requests(), "GET /repos/acme/widgets") {
					t.Errorf("GitHub was asked %q: the default branch was read for a run GitHub answered %d for", github.requests(), status)
				}
			})
		}
	}
}

func TestAGitHubReadBackGitHubFailsIsAnErrorThatHoldsNoLimit(t *testing.T) {
	t.Parallel()
	for _, read := range readBackReads() {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			routes := readBackRoutes()
			routes[read.path] = readBackRefusal(http.StatusBadGateway, `{"message":"Server Error"}`)
			github := newReadBackGitHub(t, routes)
			w, _ := readBackRuntime(github)

			found, err := read.read(t.Context(), w.githubReadBack())

			var later *intake.RetryLater
			if found || !githubAnswered(err, http.StatusBadGateway) || errors.As(err, &later) {
				t.Fatalf("the read-back = found %v, %v; want GitHub's 502 returned as an error and no RetryLater: a 5xx read as not found would acknowledge a fact GitHub never answered for", found, err)
			}
			if left := w.readBackLimitLeft("acme"); left > 0 {
				t.Fatalf("a 502 held acme's read-backs for %s, want no hold: only GitHub's rate limit holds", left)
			}
		})
	}
}

func TestAGitHubReadBackGitHubLimitsWaitsGitHubsWaitAndHoldsThatOwnerAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		limit                   http.HandlerFunc
		waitAtLeast, waitAtMost time.Duration
	}{
		{name: "a 403 whose headers leave no call until a reset", limit: readBackLimit(90 * time.Second),
			waitAtLeast: 80 * time.Second, waitAtMost: 91 * time.Second},
		{name: "a 403 whose body alone names the primary limit",
			limit:       readBackRefusal(http.StatusForbidden, `{"message":"API rate limit exceeded for installation ID 1"}`),
			waitAtLeast: time.Minute, waitAtMost: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			routes := readBackRoutes()
			routes["/repos/acme/widgets/pulls/7"] = tc.limit
			routes["/repos/globex/gizmos/pulls/3"] = readBackAnswer(readBackPullJSON)
			github := newReadBackGitHub(t, routes)
			w, _ := readBackRuntime(github)
			reader := w.githubReadBack()

			_, found, err := reader.PullRequest(t.Context(), "acme/widgets", 7)

			var later *intake.RetryLater
			if found || !errors.As(err, &later) || later.After < tc.waitAtLeast || later.After > tc.waitAtMost {
				t.Fatalf("a rate-limited read-back = found %v, %v; want an intake.RetryLater of GitHub's wait, between %s and %s: a limit returned as a plain error is retried every second through it",
					found, err, tc.waitAtLeast, tc.waitAtMost)
			}
			if left := w.readBackLimitLeft("acme"); left <= 0 {
				t.Fatalf("acme's read-back hold = %s after GitHub's rate limit, want it held", left)
			}
			if left := w.rateLimitLeft(); left > 0 {
				t.Fatalf("the review App's hold = %s after the implement App's limit, want none: one installation's limit holds no other's", left)
			}
			asked := len(github.requests())
			if _, found, err := reader.Review(t.Context(), "acme/widgets", 7, 11); found || !errors.As(err, &later) {
				t.Fatalf("a review read on acme within the hold = found %v, %v; want an intake.RetryLater", found, err)
			}
			if _, found, err := reader.PullRequest(t.Context(), "acme/widgets", 7); found || !errors.As(err, &later) {
				t.Fatalf("a second read on acme within the hold = found %v, %v; want an intake.RetryLater", found, err)
			}
			if now := len(github.requests()); now != asked {
				t.Fatalf("GitHub was asked %d more times within acme's hold, want none: %q", now-asked, github.requests())
			}
			if _, found, err := reader.PullRequest(t.Context(), "globex/gizmos", 3); err != nil || !found {
				t.Fatalf("a read on globex within acme's hold = found %v, %v; want it read: a hold keyed to no owner holds every installation", found, err)
			}
		})
	}
}

func TestAGitHubReadBackWithinTheOwnersHeldLimitMintsNothingAndAsksNothing(t *testing.T) {
	t.Parallel()
	github := newReadBackGitHub(t, readBackRoutes())
	w, tokens := readBackRuntime(github)
	w.holdReadBackLimit("ACME", 2*time.Minute)

	_, found, err := w.githubReadBack().Review(t.Context(), "acme/widgets", 7, 11)

	var later *intake.RetryLater
	if found || !errors.As(err, &later) || later.After <= 0 || later.After > 2*time.Minute {
		t.Fatalf("a read-back within the hold = found %v, %v; want an intake.RetryLater of the wait left", found, err)
	}
	if asked, minted := github.requests(), tokens.mints(); len(asked) != 0 || len(minted) != 0 {
		t.Fatalf("within acme's hold GitHub was asked %q and the token source %q, want neither: a hold read after the mint, or keyed by the owner's case, fails here", asked, minted)
	}
}

func TestAReviewGitHubAnswersOnAnotherPullRequestIsNoReviewOfTheDeliverys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pullRequestURL string
		found                bool
	}{
		{name: "on the pull request asked", pullRequestURL: "https://api.github.com/repos/acme/widgets/pulls/7", found: true},
		{name: "on a pull request whose number ends in the one asked", pullRequestURL: "https://api.github.com/repos/acme/widgets/pulls/17"},
		{name: "on a pull request whose number starts with the one asked", pullRequestURL: "https://api.github.com/repos/acme/widgets/pulls/77"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			routes := readBackRoutes()
			routes["/repos/acme/widgets/pulls/7/reviews/11"] = readBackAnswer(readBackReviewJSON(tc.pullRequestURL))
			github := newReadBackGitHub(t, routes)
			w, _ := readBackRuntime(github)
			var logged syncBuffer
			w.log = slog.New(slog.NewJSONHandler(&logged, nil))

			review, found, err := w.githubReadBack().Review(t.Context(), "acme/widgets", 7, 11)

			if err != nil || found != tc.found {
				t.Fatalf("a review GitHub answers with pull_request_url %s = found %v, %v; want found %v and no error: a check that matches the URL's tail without its slash, or anywhere in it, fails here",
					tc.pullRequestURL, found, err, tc.found)
			}
			if tc.found && review != readBackReviewWant {
				t.Fatalf("the review = %#v, want %#v", review, readBackReviewWant)
			}
			if named := strings.Contains(logged.String(), `"pull_request_url":"`+tc.pullRequestURL+`"`); named == tc.found {
				t.Fatalf("log = %s, want a line naming the pull_request_url exactly when the review is refused", logged.String())
			}
		})
	}
}

func TestEachGitHubReadBackIsConditionalOnGitHubsLastAnswer(t *testing.T) {
	t.Parallel()
	var notModified atomic.Int32
	routes := readBackRoutes()
	// The repository read is the watched run's default branch, which WorkflowRun asks GitHub for
	// afresh every time (defaultBranches.Fresh), so it is left out of the conditional rounds.
	const repository = "/repos/acme/widgets"
	for path, route := range routes {
		if path == repository {
			continue
		}
		routes[path] = func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") == `"v1"` {
				notModified.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			route(w, r)
		}
	}
	github := newReadBackGitHub(t, routes)
	w, _ := readBackRuntime(github)
	reader := w.githubReadBack()
	readAll := func() []any {
		t.Helper()
		pull, pullFound, pullErr := reader.PullRequest(t.Context(), "acme/widgets", 7)
		review, reviewFound, reviewErr := reader.Review(t.Context(), "acme/widgets", 7, 11)
		checks, checksFound, checksErr := reader.Checks(t.Context(), "acme/widgets", readBackSHA)
		run, runFound, runErr := reader.WorkflowRun(t.Context(), "acme/widgets", 555, 2)
		if err := errors.Join(pullErr, reviewErr, checksErr, runErr); err != nil || !pullFound || !reviewFound || !checksFound || !runFound {
			t.Fatalf("the read-backs = %v, found %v %v %v %v; want each found", err, pullFound, reviewFound, checksFound, runFound)
		}
		return []any{pull, review, checks, run}
	}
	first := readAll()
	before := len(github.requests())

	second := readAll()

	again := len(github.requests()) - before
	if !reflect.DeepEqual(first, second) || !reflect.DeepEqual(first, []any{readBackPullWant, readBackReviewWant, readBackChecksWant, readBackRunWant}) {
		t.Fatalf("the reads answered by GitHub's 304 = %#v, want what the first reads answered, %#v", second, first)
	}
	if got := int(notModified.Load()); again <= 1 || got != again-1 {
		t.Fatalf("GitHub answered %d of the second round's %d requests 304, want every one but the fresh read of %s: a read-back whose GETs do not carry the runtime's etags spends the installation's limit on every unchanged answer", got, again, repository)
	}
}

func TestAGitHubReadBackWhoseTokenGitHubRefusesMintsAgainAndReadsOnceMore(t *testing.T) {
	t.Parallel()
	var refused atomic.Int32
	routes := readBackRoutes()
	pull := routes["/repos/acme/widgets/pulls/7"]
	routes["/repos/acme/widgets/pulls/7"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer implement-acme-0" {
			refused.Add(1)
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		pull(w, r)
	}
	github := newReadBackGitHub(t, routes)
	w, tokens := readBackRuntime(github)

	got, found, err := w.githubReadBack().PullRequest(t.Context(), "acme/widgets", 7)

	if err != nil || !found || got != readBackPullWant {
		t.Fatalf("a read-back whose first token GitHub refused = %#v, found %v, %v; want GitHub's answer to the read made again with a fresh token", got, found, err)
	}
	if forgot := tokens.forgets(); !slices.Equal(forgot, []string{"implement acme"}) || refused.Load() != 1 {
		t.Fatalf("leases dropped %q after %d refusals, want the implement App's on acme dropped once: a 401 that keeps the refused lease reads with it again", forgot, refused.Load())
	}
	if asked := github.requests(); len(asked) != 2 {
		t.Fatalf("GitHub was asked %q, want the read and its one retry", asked)
	}
}

func TestAGitHubReadBackWhoseTokenGitHubRefusesTwiceIsAnError(t *testing.T) {
	t.Parallel()
	routes := readBackRoutes()
	routes["/repos/acme/widgets/pulls/7"] = readBackRefusal(http.StatusUnauthorized, `{"message":"Bad credentials"}`)
	github := newReadBackGitHub(t, routes)
	w, tokens := readBackRuntime(github)

	_, found, err := w.githubReadBack().PullRequest(t.Context(), "acme/widgets", 7)

	if found || !githubAnswered(err, http.StatusUnauthorized) {
		t.Fatalf("a read-back GitHub refused twice = found %v, %v; want GitHub's 401 returned as an error, so intake naks the delivery", found, err)
	}
	if asked, forgot := github.requests(), tokens.forgets(); len(asked) != 2 || len(forgot) != 1 {
		t.Fatalf("GitHub was asked %q and leases dropped %q, want two reads and one drop: a read-back that retries a refused token more than once, or never, fails here", asked, forgot)
	}
}

func TestEachGitHubReadBackCountsUnderACallerKindOfItsOwn(t *testing.T) {
	// Not parallel: it sets the REST client transport of the whole process (githubrest.SetTransport).
	counter := githubrate.NewCounter()
	counter.Register("implement-acme-0", "71")
	githubrest.SetTransport(counter.Transport(nil))
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	github := newReadBackGitHub(t, readBackRoutes())
	w, tokens := readBackRuntime(github)
	reader := w.githubReadBack()

	_, pullFound, pullErr := reader.PullRequest(t.Context(), "acme/widgets", 7)
	_, reviewFound, reviewErr := reader.Review(t.Context(), "acme/widgets", 7, 11)
	_, checksFound, checksErr := reader.Checks(t.Context(), "acme/widgets", readBackSHA)
	_, runFound, runErr := reader.WorkflowRun(t.Context(), "acme/widgets", 555, 2)

	if err := errors.Join(pullErr, reviewErr, checksErr, runErr); err != nil || !pullFound || !reviewFound || !checksFound || !runFound {
		t.Fatalf("the read-backs = %v, found %v %v %v %v; want each found", err, pullFound, reviewFound, checksFound, runFound)
	}
	core, _ := counter.Own("71")
	want := map[string]int{"merge_readback": 1, "review_readback": 1, "checks_readback": 6, "watched_run_readback": 1, "default_branch": 1}
	if !maps.Equal(core, want) {
		t.Fatalf("installation 71's own core calls = %v, want %v: a read-back tagged with another read-back's caller kind, or with none, fails here", core, want)
	}
	wantMints := []string{"implement acme merge_readback", "implement acme review_readback", "implement acme checks_readback",
		"implement acme watched_run_readback", "implement acme default_branch"}
	if minted := tokens.mints(); !slices.Equal(minted, wantMints) {
		t.Fatalf("mints = %q, want %q: a mint asked before the read-back tags its context counts under another kind", minted, wantMints)
	}
}

func TestAReviewReadBackAnswersADeliveredBodyWithGitHubsWholeOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		delivered intake.PullRequestReview
	}{
		{name: "the review App's review whose body Envoy capped", delivered: intake.PullRequestReview{Repo: "acme/widgets", Number: 7, ID: 11,
			State: "approved", CommitID: "h3ad", Author: "legion-reviewer[bot]", Body: "Approved, the who", BodyTruncated: true}},
		{name: "a person's review whose delivered body is not GitHub's", delivered: intake.PullRequestReview{Repo: "acme/widgets", Number: 7, ID: 11,
			State: "approved", CommitID: "h3ad", Author: "a-writer", Body: "a body GitHub never held"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newReadBackGitHub(t, readBackRoutes())
			w, _ := readBackRuntime(github)

			answer, err := intake.ReadReviewBack(t.Context(), w.githubReadBack().Review, tc.delivered)

			if err != nil || !answer.Applies || answer.Fact.Body != readBackReviewBody || answer.Fact.BodyTruncated {
				t.Fatalf("the review read back = %#v, %v; want it applying with GitHub's whole body, not truncated: a read-back that keeps the delivered body applies whatever the delivery said", answer, err)
			}
			if asked := github.requests(); !slices.Equal(asked, []string{"GET /repos/acme/widgets/pulls/7/reviews/11"}) {
				t.Fatalf("GitHub was asked %q, want the review read once whoever wrote it", asked)
			}
		})
	}
}

func TestAReviewReadBackOnAnOwnerTheReviewAppIsNotInstalledOnReadsAsTheImplementApp(t *testing.T) {
	t.Parallel()
	github := newReadBackGitHub(t, readBackRoutes())
	w, tokens := readBackRuntime(github)

	review, found, err := w.githubReadBack().Review(t.Context(), "acme/widgets", 7, 11)

	if err != nil || !found || review != readBackReviewWant {
		t.Fatalf("a review read back where the review App is not installed = %#v, found %v, %v; want GitHub's review: the read-back is the implement App's, so the review App's installation is no condition of it", review, found, err)
	}
	if minted := tokens.mints(); !slices.Equal(minted, []string{"implement acme review_readback"}) {
		t.Fatalf("mints = %q, want the implement App's alone: a review read-back minted as the review App fails where that App is not installed", minted)
	}
}
