package githubrate_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
)

// Route names one endpoint's calls alike, whatever item they name: the owner and the repository,
// an issue's or a pull request's number, a review's, a comment's, a check run's or a check suite's
// id, a commit by its hash or any ref, a collaborator's or a user's login, and a branch's name,
// which keeps its slashes. Each set is one route. A GitHub Enterprise Server's /api/v3 root is left
// out, and a token's mint is MintRoute.
func TestRouteNamesOneEndpointsCallsAlike(t *testing.T) {
	for _, row := range []struct {
		method string
		paths  []string
		want   string
	}{
		{http.MethodGet, []string{"/repos/acme/web/issues/7", "/api/v3/repos/acme/web/issues/7", "/repos/other/site/issues/12"}, "GET /repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/issues/7/", "/repos/acme/web/issues/7?per_page=1"}, "GET /repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/%69ssues/7", "/repos/acme/web/%69%73sues/7"}, "GET /repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, []string{"/repositories/9/issues/7", "/repositories/12/issues/1"}, "GET /repositories/{id}/issues/{id}"},
		{http.MethodPost, []string{"/app/installations/77/access_tokens", "/api/v3/app/installations/88/access_tokens"}, githubrate.MintRoute},
		{http.MethodGet, []string{"/repos/acme/web/pulls/7/reviews/123456789", "/repos/acme/web/pulls/8/reviews/987654321"}, "GET /repos/{owner}/{repo}/pulls/{id}/reviews/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/collaborators/octo-cat/permission", "/repos/acme/web/collaborators/legion-reviewer%5Bbot%5D/permission"}, "GET /repos/{owner}/{repo}/collaborators/{id}/permission"},
		{http.MethodGet, []string{"/repos/acme/web/git/ref/heads/main", "/repos/acme/web/git/ref/heads/legion/LEGION-208"}, "GET /repos/{owner}/{repo}/git/ref/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/git/matching-refs/heads/main", "/repos/acme/web/git/matching-refs/heads/legion/LEGION-208"}, "GET /repos/{owner}/{repo}/git/matching-refs/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/compare/main...legion/LEGION-208", "/repos/acme/web/compare/0123456789abcdef0123456789abcdef01234567...main"}, "GET /repos/{owner}/{repo}/compare/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/rules/branches/release/v7.1", "/repos/acme/web/rules/branches/main"}, "GET /repos/{owner}/{repo}/rules/branches/{ref}"},
		{http.MethodGet, []string{"/users/octo-cat", "/users/legion-implementer%5Bbot%5D"}, "GET /users/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/commits/0123456789abcdef0123456789abcdef01234567/pulls", "/repos/acme/web/commits/89abcdef0123456789abcdef0123456789abcdef/pulls"}, "GET /repos/{owner}/{repo}/commits/{id}/pulls"},
		{http.MethodPost, []string{"/repos/acme/web/git/refs"}, "POST /repos/{owner}/{repo}/git/refs"},
		{http.MethodGet, []string{"/repos/acme/web/commits/0123456789abcdef0123456789abcdef01234567/check-runs", "/repos/other/site/commits/fedcba9876543210fedcba9876543210fedcba98/check-runs?per_page=100&page=2"}, "GET /repos/{owner}/{repo}/commits/{id}/check-runs"},
		{http.MethodGet, []string{"/repos/acme/web/commits/0123456789abcdef0123456789abcdef01234567/check-suites", "/repos/other/site/commits/fedcba9876543210fedcba9876543210fedcba98/check-suites"}, "GET /repos/{owner}/{repo}/commits/{id}/check-suites"},
		{http.MethodGet, []string{"/repos/acme/web/commits/0123456789abcdef0123456789abcdef01234567/status", "/repos/other/site/commits/main%2Ffeature/status"}, "GET /repos/{owner}/{repo}/commits/{id}/status"},
		{http.MethodGet, []string{"/repos/acme/web/statuses/0123456789abcdef0123456789abcdef01234567", "/repos/other/site/statuses/fedcba9876543210fedcba9876543210fedcba98"}, "GET /repos/{owner}/{repo}/statuses/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/check-runs/123", "/repos/other/site/check-runs/987654321"}, "GET /repos/{owner}/{repo}/check-runs/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/check-suites/456", "/repos/other/site/check-suites/7"}, "GET /repos/{owner}/{repo}/check-suites/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/pulls/7", "/repos/other/site/pulls/12"}, "GET /repos/{owner}/{repo}/pulls/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/actions/workflows/ci.yml/runs", "/repos/acme/web/actions/workflows/1234/runs"}, "GET /repos/{owner}/{repo}/actions/workflows/{id}/runs"},
		{http.MethodGet, []string{"/repos/acme/web/branches/main", "/repos/acme/web/branches/release/v7.1", "/repos/acme/web/branches/team/protection/fix", "/repos/acme/web/branches/release%2Fprotection", "/repos/acme/web/branches/team/release%2Fprotection"}, "GET /repos/{owner}/{repo}/branches/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/actions/runs?head_sha=0123456789abcdef0123456789abcdef01234567", "/repos/other/site/actions/runs?per_page=100"}, "GET /repos/{owner}/{repo}/actions/runs"},
		{http.MethodGet, []string{"/repos/acme/web/git/trees/abc%3Adir", "/repos/acme/web/git/trees/0123456789abcdef0123456789abcdef01234567"}, "GET /repos/{owner}/{repo}/git/trees/{id}"},
	} {
		for _, path := range row.paths {
			if got := githubrate.Route(row.method, path); got != row.want {
				t.Errorf("Route(%s, %s) = %q, want %q", row.method, path, got, row.want)
			}
		}
	}
}

// The Counter remembers, per installation and route, the window the last answer on that route
// named (LastWindow): its resource and its reset, from an answer to a registered installation
// token with a used count above 0, a refusal among them. An idle answer moves no route's memory,
// and an answer to another installation's token moves only that installation's.
func TestTheCounterRemembersEachRoutesLastWindow(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	x, y, z := now.Add(30*time.Minute), now.Add(50*time.Minute), now.Add(40*time.Minute)
	idleReset := now.Add(59 * time.Minute)
	route := func(r *http.Request) string {
		switch {
		case strings.Contains(r.URL.Path, "/issues/"):
			return "X"
		case strings.Contains(r.URL.Path, "/pulls/"):
			return "Y"
		}
		return ""
	}
	windows := githubratetest.NewRateWindows(route, nil, map[string]githubratetest.RateWindow{
		"X": {Used: 10, Limit: 15000, Reset: x}, "Y": {Used: 100, Limit: 15000, Reset: y},
	})
	other := githubratetest.NewRateWindows(func(*http.Request) string { return "X" }, nil, map[string]githubratetest.RateWindow{
		"X": {Used: 20, Limit: 15000, Reset: z},
	})
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("X-Test-Idle") != "":
			// GitHub's idle answer: used 0 and a reset an hour out, on no window this test opened.
			w.Header().Set("X-RateLimit-Resource", githubrate.Core)
			w.Header().Set("X-RateLimit-Used", "0")
			w.Header().Set("X-RateLimit-Limit", "15000")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(idleReset.Unix(), 10))
		case r.Header.Get("Authorization") == "Bearer ghs_88":
			if other.Answer(w, r) {
				return
			}
		default:
			if windows.Answer(w, r) {
				return
			}
		}
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(github.Close)
	counter := githubrate.NewCounter()
	counter.Register("ghs_77", "77")
	counter.Register("ghs_88", "88")
	client := &http.Client{Transport: counter.Transport(github.URL, nil)}
	get := func(path, token string, idle bool) int {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, github.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		if idle {
			request.Header.Set("X-Test-Idle", "1")
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	issues := githubrate.Route(http.MethodGet, "/repos/acme/web/issues/1")
	pulls := githubrate.Route(http.MethodGet, "/repos/acme/web/pulls/1")
	wantLast := func(what, installation, route string, reset time.Time) {
		t.Helper()
		resource, got, ok := counter.LastWindow(installation, route)
		if !ok || resource != githubrate.Core || !got.Equal(reset) {
			t.Fatalf("%s: LastWindow(%s, %s) = %q, %s, %t; want core, %s", what, installation, route, resource, got.Format(time.TimeOnly), ok, reset.Format(time.TimeOnly))
		}
	}

	if _, _, ok := counter.LastWindow("77", issues); ok {
		t.Fatalf("a route no answer named has a last window")
	}
	get("/repos/acme/web/issues/1", "ghs_77", false)
	get("/repos/acme/web/pulls/1", "ghs_77", false)
	wantLast("after one answer on each route", "77", issues, x)
	wantLast("after one answer on each route", "77", pulls, y)

	get("/repos/acme/web/issues/2", "ghs_77", true)
	wantLast("after an idle answer on the issues route", "77", issues, x)

	nextX := x.Add(time.Hour)
	windows.Set("X", githubratetest.RateWindow{Used: 15000, Limit: 15000, Reset: nextX})
	if status := get("/repos/acme/web/issues/3", "ghs_77", false); status != http.StatusForbidden {
		t.Fatalf("the stand-in answered the issues read at X's limit %d, want its 403", status)
	}
	wantLast("after a refusal on the issues route that names X'", "77", issues, nextX)

	get("/repos/acme/web/issues/4", "ghs_88", false)
	wantLast("after installation 88's answer on the issues route", "77", issues, nextX)
	wantLast("installation 88's own answer", "88", issues, z)
	wantLast("installation 77's pulls route, which nothing since moved", "77", pulls, y)
}

// GitHub's primary refusal names the window that refused by its resource and its reset, with no
// requests remaining; it is that route's last window even where it carries no X-RateLimit-Used, so
// the hold that refusal records stops the route's next call.
func TestARefusalWithNoUsedCountIsItsRoutesLastWindow(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Resource", githubrate.Core)
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for installation ID 77."}`))
	}))
	t.Cleanup(github.Close)
	counter := githubrate.NewCounter()
	counter.Register("ghs_77", "77")
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, github.URL+"/repos/acme/web/issues/1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer ghs_77")
	response, err := (&http.Client{Transport: counter.Transport(github.URL, nil)}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	resource, got, ok := counter.LastWindow("77", githubrate.Route(http.MethodGet, "/repos/acme/web/issues/1"))
	if !ok || resource != githubrate.Core || !got.Equal(reset) {
		t.Fatalf("LastWindow after a refusal with no used count = %q, %s, %t; want core, %s", resource, got, ok, reset)
	}
}

// Route keeps each endpoint's own segments: issue events are no issue, and a branch's protection
// and rename are not the branch. A path Route does not know, and a branch's protection or rename
// path, whose branch name may hold slashes, is its route as it came, the query and /api/v3 aside:
// Route guesses no item in it, so a number in an unknown endpoint, a label's name or an org's login
// stays, and an escaped slash stays escaped as it came. Each pair is two routes.
func TestRouteKeepsEachEndpointApart(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct{ method, path, want string }{
		{http.MethodGet, "/repos/acme/web/issues/events", "GET /repos/{owner}/{repo}/issues/events"},
		{http.MethodGet, "/repos/acme/web/issues/events/5", "GET /repos/{owner}/{repo}/issues/events/{id}"},
		{http.MethodGet, "/repos/acme/web/issues/comments/5", "GET /repos/{owner}/{repo}/issues/comments/{id}"},
		{http.MethodGet, "/repos/acme/web/branches/main/protection", "GET /repos/acme/web/branches/main/protection"},
		{http.MethodGet, "/api/v3/repos/acme/web/branches/release/v7/protection/required_status_checks?x=1", "GET /repos/acme/web/branches/release/v7/protection/required_status_checks"},
		{http.MethodPost, "/repos/acme/web/branches/main/rename", "POST /repos/acme/web/branches/main/rename"},
		{http.MethodGet, "/repos/acme/web/labels/bug", "GET /repos/acme/web/labels/bug"},
		{http.MethodGet, "/repos/acme/web/traffic/views/123", "GET /repos/acme/web/traffic/views/123"},
		{http.MethodGet, "/orgs/acme/installation", "GET /orgs/acme/installation"},
		{http.MethodGet, "/search/code%2fx", "GET /search/code%2fx"},
		{http.MethodGet, "/rate_limit", "GET /rate_limit"},
	} {
		if got := githubrate.Route(row.method, row.path); got != row.want {
			t.Errorf("Route(%s, %s) = %q, want %q", row.method, row.path, got, row.want)
		}
	}
	for _, pair := range [][2]string{
		{"GET /repos/acme/web/issues/events", "GET /repos/acme/web/issues/7"},
		{"GET /repos/acme/web/issues/comments/5", "GET /repos/acme/web/issues/events/5"},
		{"GET /repos/acme/web/branches/main", "GET /repos/acme/web/branches/main/protection"},
		{"GET /repos/acme/web/branches/main/protection", "GET /repos/other/site/branches/main/protection"},
		{"GET /repos/acme/web/commits/" + sha + "/check-runs", "GET /repos/acme/web/commits/" + sha + "/check-suites"},
		{"GET /repos/acme/web/commits/" + sha + "/check-runs", "GET /repos/acme/web/commits/" + sha + "/status"},
		{"GET /repos/acme/web/pulls", "POST /repos/acme/web/pulls"},
		{"GET /repos/acme/web/labels/bug", "GET /repos/acme/web/labels/wontfix"},
		{"GET /repos/acme/web/traffic/views/123", "GET /repos/acme/web/traffic/views/456"},
		{"GET /search/code%2Fx", "GET /search/code/x"},
	} {
		a, b := strings.Fields(pair[0]), strings.Fields(pair[1])
		if githubrate.Route(a[0], a[1]) == githubrate.Route(b[0], b[1]) {
			t.Errorf("%s and %s share the route %s, want two", pair[0], pair[1], githubrate.Route(a[0], a[1]))
		}
	}
}

// scriptedGitHub answers each request as its query asks: the status (200 where it names none), the
// rate headers resource, used, remaining and reset (an epoch second) where it names them, a
// Location, and the body; where it names cut, the body is cut short: the answer declares more
// bytes than it sends, and the connection closes, so the reader meets an unexpected EOF.
func scriptedGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		for header, name := range map[string]string{
			"X-RateLimit-Resource": "resource", "X-RateLimit-Used": "used", "X-RateLimit-Remaining": "remaining",
			"X-RateLimit-Reset": "reset", "Location": "location",
		} {
			if value := query.Get(name); value != "" {
				w.Header().Set(header, value)
			}
		}
		w.Header().Set("X-RateLimit-Limit", "15000")
		status := http.StatusOK
		if named := query.Get("status"); named != "" {
			status, _ = strconv.Atoi(named)
		}
		body := query.Get("body")
		if query.Get("cut") != "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+64))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		if query.Get("cut") != "" {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// answering is the query that makes scriptedGitHub answer with resource, used (none where it is
// below 0) and reset, and each further name and value of more.
func answering(resource string, used int, reset time.Time, more ...string) string {
	query := url.Values{"resource": {resource}, "reset": {strconv.FormatInt(reset.Unix(), 10)}}
	if used >= 0 {
		query.Set("used", strconv.Itoa(used))
	}
	for i := 0; i+1 < len(more); i += 2 {
		query.Set(more[i], more[i+1])
	}
	return query.Encode()
}

// getAs sends GET base+target with token, where it is not empty, under ctx, through client, and
// answers the status, 0 for a call that got no answer.
func getAs(t *testing.T, ctx context.Context, client *http.Client, target, token string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	_ = response.Body.Close()
	return response.StatusCode
}

// A hold on a window stops a route's call only where both the hold's reset and the reset the
// route's last answer named lie nearest to one first reset of that resource's live windows
// (MatchesWindow): an exact reset is always its own window, a drift of minutes is the same window,
// and two resets within five minutes of each other are not one window where they lie nearest to
// two first resets six minutes apart. A reset as near to two first resets matches neither. A
// search window is matched to its own first reset, and never to core's at the same reset.
func TestAHoldMatchesItsRouteByOneFirstResetNotByPairwiseDrift(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	x := now.Add(20 * time.Minute)
	y := x.Add(6 * time.Minute)
	github := scriptedGitHub(t)
	counter := githubrate.NewCounter()
	counter.Register("ghs_77", "77")
	client := &http.Client{Transport: counter.Transport(github.URL, nil)}
	get := func(path, query string) {
		t.Helper()
		if status := getAs(t, t.Context(), client, github.URL+path+"?"+query, "ghs_77"); status != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200", path, status)
		}
	}
	const runsPath = "/repos/acme/web/commits/0123456789abcdef0123456789abcdef01234567/check-runs"
	get("/repos/acme/web/issues/1", answering(githubrate.Core, 10, x))
	get("/repos/acme/web/pulls/1", answering(githubrate.Core, 20, y))
	get(runsPath, answering(githubrate.Core, 21, x.Add(4*time.Minute)))
	get("/repos/acme/web/pulls/1/reviews", answering(githubrate.Core, 11, x.Add(-4*time.Minute)))
	get("/search/issues", answering("search", 3, x))
	issues := githubrate.Route(http.MethodGet, "/repos/acme/web/issues/1")
	pulls := githubrate.Route(http.MethodGet, "/repos/acme/web/pulls/1")
	runs := githubrate.Route(http.MethodGet, runsPath)
	reviews := githubrate.Route(http.MethodGet, "/repos/acme/web/pulls/1/reviews")
	searches := githubrate.Route(http.MethodGet, "/search/issues")
	for _, row := range []struct {
		name, installation, route, resource string
		reset                               time.Time
		want                                bool
	}{
		{"X's own reset on X's route", "77", issues, githubrate.Core, x, true},
		{"a reset of X drifted two minutes, on X's route", "77", issues, githubrate.Core, x.Add(-2 * time.Minute), true},
		{"Y's reset on Y's route", "77", pulls, githubrate.Core, y, true},
		{"X's row on a route whose answer drifted four minutes from X, nearer Y", "77", runs, githubrate.Core, x, false},
		{"Y's row on that route", "77", runs, githubrate.Core, y.Add(time.Minute), true},
		{"the exact reset that route's answer named", "77", runs, githubrate.Core, x.Add(4 * time.Minute), true},
		{"a row six minutes from an X route's drifted answer, both nearest X", "77", reviews, githubrate.Core, x.Add(2 * time.Minute), true},
		{"a reset as near to X as to Y", "77", issues, githubrate.Core, x.Add(3 * time.Minute), false},
		{"core's row at the search route's reset", "77", searches, githubrate.Core, x, false},
		{"search's row at the search route's reset", "77", searches, "search", x, true},
		{"search's row drifted a minute", "77", searches, "search", x.Add(time.Minute), true},
		{"search's row on a core route", "77", issues, "search", x, false},
		{"a route no answer named", "77", githubrate.Route(http.MethodGet, "/repos/acme/web/git/trees/abc"), githubrate.Core, x, false},
		{"another installation's route", "88", issues, githubrate.Core, x, false},
	} {
		if got := counter.MatchesWindow(row.installation, row.route, row.resource, row.reset); got != row.want {
			t.Errorf("%s: MatchesWindow(%s, %s, %s, %s) = %t, want %t", row.name, row.installation, row.route, row.resource, row.reset.Format(time.TimeOnly), got, row.want)
		}
	}
}

// Only the final answer of a call teaches its route a window, credited to the route of the call's
// first request (WithRoute): an answer GitHub charged that names a window with a used count, or a
// primary refusal of it with no used count. A 304, an idle answer, a secondary limit's refusal, a
// redirect's own answer, an answer to a call that carried no credential (a redirect off GitHub
// strips it), a call with no answer and GET /rate_limit leave the route's window as it was.
func TestOnlyACallsFinalPrimaryAnswerTeachesItsRoute(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	x, y, z, w := now.Add(20*time.Minute), now.Add(50*time.Minute), now.Add(35*time.Minute), now.Add(42*time.Minute)
	github := scriptedGitHub(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	counter := githubrate.NewCounter()
	counter.Register("ghs_77", "77")
	client := &http.Client{Transport: counter.Transport(github.URL, nil)}
	route := githubrate.Route(http.MethodGet, "/repos/acme/web/issues/1")
	asked := githubrate.WithRoute(t.Context(), route)
	learned := func(what string, want time.Time) {
		t.Helper()
		if resource, got, ok := counter.LastWindow("77", route); !ok || resource != githubrate.Core || !got.Equal(want) {
			t.Fatalf("%s: LastWindow = %q, %s, %t; want core, %s", what, resource, got.Format(time.TimeOnly), ok, want.Format(time.TimeOnly))
		}
	}
	unknown := func(what, path string) {
		t.Helper()
		if _, _, ok := counter.LastWindow("77", githubrate.Route(http.MethodGet, path)); ok {
			t.Fatalf("%s: the route of %s knows a window, want none", what, path)
		}
	}
	secondary := `{"message":"You have exceeded a secondary rate limit."}`
	primary := `{"message":"API rate limit exceeded for installation ID 77."}`
	overPeek := primary + strings.Repeat(" ", (64<<10)+1-len(primary))

	getAs(t, t.Context(), client, github.URL+"/repos/acme/web/issues/1?"+answering(githubrate.Core, 5, x), "ghs_77")
	learned("an answer that names X", x)
	for _, step := range []struct {
		name   string
		ctx    context.Context
		target string
		token  string
	}{
		{"a 304 that names Y", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, 6, y, "status", "304"), "ghs_77"},
		{"an idle answer that names Y", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, 0, y), "ghs_77"},
		{"a 200 with no used count and no requests remaining that names Y", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, -1, y, "remaining", "0"), "ghs_77"},
		{"a secondary limit's refusal that names Y", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, -1, y, "status", "403", "remaining", "0", "body", secondary), "ghs_77"},
		{"a secondary limit's refusal with a used count that names Y", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, 9, y, "status", "403", "remaining", "12", "body", secondary), "ghs_77"},
		{"a primary refusal whose body exceeds the 64 KiB peek", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, 9, y, "status", "403", "remaining", "0", "body", overPeek), "ghs_77"},
		{"a refusal with no requests remaining and a used count, cut short before its wording, that names Y", t.Context(), github.URL + "/repos/acme/web/issues/1?" + answering(githubrate.Core, 9, y, "status", "403", "remaining", "0", "body", secondary[:24], "cut", "1"), "ghs_77"},
		{"a redirect that names Y to an answer that names none", asked, github.URL + "/repos/acme/old/issues/1?" + answering(githubrate.Core, 7, y, "status", "301", "location", "/repositories/9/issues/1"), "ghs_77"},
		{"an answer that names Y to a call with no credential", asked, github.URL + "/repositories/9/issues/1?" + answering(githubrate.Core, 8, y), ""},
		{"a call with no answer", asked, gone.URL + "/repos/acme/web/issues/1", "ghs_77"},
		{"GET /rate_limit that names Y", t.Context(), github.URL + "/rate_limit?" + answering(githubrate.Core, 9, y), "ghs_77"},
	} {
		getAs(t, step.ctx, client, step.target, step.token)
		learned(step.name, x)
	}
	unknown("the redirect's hop", "/repositories/9/issues/1")
	unknown("GET /rate_limit", "/rate_limit")

	getAs(t, asked, client, github.URL+"/repos/acme/old/issues/1?"+answering(githubrate.Core, 7, y, "status", "301", "location", "/repositories/9/issues/1?"+answering(githubrate.Core, 9, z)), "ghs_77")
	learned("a redirect to an answer that names Z", z)
	unknown("the redirect's hop, whose answer the call's first request is credited with", "/repositories/9/issues/1")
	getAs(t, t.Context(), client, github.URL+"/repos/acme/web/issues/1?"+answering(githubrate.Core, -1, w, "status", "403", "remaining", "0", "body", primary), "ghs_77")
	learned("a primary refusal with no used count that names W", w)
}

// A hold on a window that has ended moves to no other window. X's first reset is ten minutes on
// and Y's six minutes after it; X's answers drift its reset two minutes on, and a refusal on X
// recorded that drifted reset, with a wait GitHub can make outlast it. While X is live, the row
// holds no route of Y's: its reset lies nearest X's first reset. Once X has reset and left the
// live windows, the nearest first reset left is Y's, four minutes off, and the row must still hold
// no route of Y's; Y's own row still holds Y's route.
func TestAHoldOnAnEndedWindowMatchesNoOtherWindow(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	clock := now
	x := now.Add(10 * time.Minute)
	y := x.Add(6 * time.Minute)
	github := scriptedGitHub(t)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	counter.Register("ghs_77", "77")
	client := &http.Client{Transport: counter.Transport(github.URL, nil)}
	get := func(path, query string) {
		t.Helper()
		if status := getAs(t, t.Context(), client, github.URL+path+"?"+query, "ghs_77"); status != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200", path, status)
		}
	}
	held := x.Add(2 * time.Minute)
	get("/repos/acme/web/issues/1", answering(githubrate.Core, 10, x))
	get("/repos/acme/web/issues/2", answering(githubrate.Core, 11, held))
	get("/repos/acme/web/pulls/1", answering(githubrate.Core, 20, y))
	pulls := githubrate.Route(http.MethodGet, "/repos/acme/web/pulls/1")

	if counter.MatchesWindow("77", pulls, githubrate.Core, held) {
		t.Fatal("control: X's row holds Y's route while X is live")
	}
	clock = held.Add(time.Second)
	if counter.MatchesWindow("77", pulls, githubrate.Core, held) {
		t.Fatal("X's row holds Y's route once X has reset, as the nearest window left")
	}
	if !counter.MatchesWindow("77", pulls, githubrate.Core, y) {
		t.Fatal("control: Y's own row does not hold Y's route")
	}
}
