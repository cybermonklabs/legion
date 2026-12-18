package githubrate_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
)

// Route names one endpoint's calls alike, whatever item they name: the owner and the repository,
// an issue's or a pull request's number, a review's or a comment's id, a collaborator's or a
// user's login, and a branch's name, which keeps its slashes. Each pair is one route. A GitHub
// Enterprise Server's /api/v3 root is left out, and a token's mint is MintRoute.
func TestRouteNamesOneEndpointsCallsAlike(t *testing.T) {
	for _, row := range []struct {
		method string
		paths  []string
		want   string
	}{
		{http.MethodGet, []string{"/repos/acme/web/issues/7", "/api/v3/repos/acme/web/issues/7", "/repos/other/site/issues/12"}, "GET /repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/issues/7/", "/repos/acme/web/issues/7?per_page=1"}, "GET /repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/%69ssues/7", "/repos/acme/web/%69%73sues/7"}, "GET /repos/{owner}/{repo}/issues/{id}"},
		{http.MethodGet, []string{"/search/code%2Fx", "/search/code%2fx"}, "GET /search/code%2Fx"},
		{http.MethodPost, []string{"/app/installations/77/access_tokens", "/api/v3/app/installations/88/access_tokens"}, githubrate.MintRoute},
		{http.MethodGet, []string{"/repos/acme/web/pulls/7/reviews/123456789", "/repos/acme/web/pulls/8/reviews/987654321"}, "GET /repos/{owner}/{repo}/pulls/{id}/reviews/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/collaborators/octo-cat/permission", "/repos/acme/web/collaborators/legion-reviewer%5Bbot%5D/permission"}, "GET /repos/{owner}/{repo}/collaborators/{id}/permission"},
		{http.MethodGet, []string{"/repos/acme/web/git/ref/heads/main", "/repos/acme/web/git/ref/heads/legion/LEGION-208"}, "GET /repos/{owner}/{repo}/git/ref/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/git/matching-refs/heads/main", "/repos/acme/web/git/matching-refs/heads/legion/LEGION-208"}, "GET /repos/{owner}/{repo}/git/matching-refs/heads/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/compare/main...legion/LEGION-208", "/repos/acme/web/compare/0123456789abcdef0123456789abcdef01234567...main"}, "GET /repos/{owner}/{repo}/compare/{ref}"},
		{http.MethodGet, []string{"/repos/acme/web/rules/branches/release/v7.1", "/repos/acme/web/rules/branches/main"}, "GET /repos/{owner}/{repo}/rules/branches/{ref}"},
		{http.MethodGet, []string{"/users/octo-cat", "/users/legion-implementer%5Bbot%5D"}, "GET /users/{id}"},
		{http.MethodGet, []string{"/repos/acme/web/commits/0123456789abcdef0123456789abcdef01234567/pulls", "/repos/acme/web/commits/89abcdef0123456789abcdef0123456789abcdef/pulls"}, "GET /repos/{owner}/{repo}/commits/{id}/pulls"},
		{http.MethodPost, []string{"/repos/acme/web/git/refs"}, "POST /repos/{owner}/{repo}/git/refs"},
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
	client := &http.Client{Transport: counter.Transport(nil)}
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
	response, err := (&http.Client{Transport: counter.Transport(nil)}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	resource, got, ok := counter.LastWindow("77", githubrate.Route(http.MethodGet, "/repos/acme/web/issues/1"))
	if !ok || resource != githubrate.Core || !got.Equal(reset) {
		t.Fatalf("LastWindow after a refusal with no used count = %q, %s, %t; want core, %s", resource, got, ok, reset)
	}
}
