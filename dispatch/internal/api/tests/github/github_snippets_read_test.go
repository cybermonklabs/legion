//go:build testhooks

package github_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/internal/contracts"
)

type snippetAtBothAddresses struct {
	name, login, repository, ref, path string
	from, to                           int
	shown                              bool
}

func requireSameAnswer(t *testing.T, ofRepository, read *httptest.ResponseRecorder) {
	t.Helper()
	if read.Code != ofRepository.Code || read.Body.String() != ofRepository.Body.String() {
		t.Errorf("the snippets read answers %d %s, want %d %s", read.Code, read.Body.String(), ofRepository.Code, ofRepository.Body.String())
	}
	for _, header := range []string{"Cache-Control", "ETag", "Content-Type", contracts.GitHubSnippetRepositoryIDHeader} {
		if got, want := read.Header().Get(header), ofRepository.Header().Get(header); got != want {
			t.Errorf("the snippets read answers %s %q, want %q", header, got, want)
		}
	}
	if cache := read.Header().Get("Cache-Control"); cache != "private, no-store" {
		t.Errorf("the snippets read answers Cache-Control %q, want private, no-store", cache)
	}
}

func snippetValidity(t *testing.T, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	stated := response.Header().Get(contracts.GitHubSnippetValidityMSHeader)
	if stated == "" {
		return 0
	}
	valid, err := strconv.ParseInt(stated, 10, 64)
	if err != nil || valid <= 0 {
		t.Fatalf("the remaining validity is %q, want a positive number of milliseconds", stated)
	}
	return valid
}

func requireSameSnippet(t *testing.T, handler http.Handler, read snippetAtBothAddresses) {
	t.Helper()
	ofRepository := apitest.DispatchRequest(t, handler, http.MethodGet,
		apitest.SnippetTarget(read.repository, read.ref, read.path, read.from, read.to), nil, read.login)
	answer := apitest.DispatchRequest(t, handler, http.MethodGet,
		apitest.SnippetsTarget(read.repository, read.ref, read.path, read.from, read.to), nil, read.login)
	requireSameAnswer(t, ofRepository, answer)
	if held, body := testserver.SnippetAnswer(t, answer); (held.Snippet != nil) != read.shown {
		t.Errorf("the snippets read answers %s, want lines: %t", body, read.shown)
	}
	before, after := snippetValidity(t, ofRepository), snippetValidity(t, answer)
	if (after > 0) != read.shown || after > before {
		t.Errorf("the snippets read holds for %d ms, want at most the %d ms of the read before it, and lines: %t", after, before, read.shown)
	}
}

func TestTheSnippetsReadAnswersAsTheSnippetOfItsRepository(t *testing.T) {
	t.Parallel()
	const openRepository, vaultRepository = "acme/open", "acme/vault"
	rig := newSnippetRig(t)
	publicProjectNaming(t, rig, "OPEN", openRepository)
	publicProjectNaming(t, rig, "MAIN", apitest.SnippetRepository)
	rig.PrivateProjectNaming(t, "VAULT", vaultRepository)
	for _, repository := range []string{openRepository, vaultRepository} {
		rig.Github.Files[repository+"@"+apitest.SnippetCommit+":main.go"] = apitest.SnippetLines(30)
	}
	for _, read := range []snippetAtBothAddresses{
		{"a public repository", "bob", openRepository, apitest.SnippetCommit, "main.go", 10, 12, true},
		{"a repository in other letters", "bob", "ACME/Open", apitest.SnippetCommit, "main.go", 10, 12, true},
		{"one line", "bob", openRepository, apitest.SnippetCommit, "main.go", 7, 0, true},
		{"a private project's default repository", "alice", vaultRepository, apitest.SnippetCommit, "main.go", 10, 12, true},
		{"the same repository for a person who does not see its project", "bob", vaultRepository, apitest.SnippetCommit, "main.go", 10, 12, false},
		{"a repository no project names", "alice", "acme/unnamed", apitest.SnippetCommit, "main.go", 10, 12, false},
		{"a branch with a slash", "alice", apitest.SnippetRepository, "feature/snippets", "main.go", 10, 12, true},
		{"lines past the end", "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 25, 31, false},
		{"a file that is not there", "alice", apitest.SnippetRepository, apitest.SnippetCommit, "missing.go", 1, 2, false},
	} {
		t.Run(read.name, func(t *testing.T) { requireSameSnippet(t, rig.Handler, read) })
	}
	fail := func(failing bool) {
		rig.Github.Mu.Lock()
		defer rig.Github.Mu.Unlock()
		rig.Github.Failing = failing
	}
	unread := snippetAtBothAddresses{"", "alice", apitest.SnippetRepository, "main", "main.go", 10, 12, false}
	fail(true)
	sent := rig.Github.Sent()
	t.Run("GitHub's failure", func(t *testing.T) { requireSameSnippet(t, rig.Handler, unread) })
	if queries := rig.Github.Queries(sent); queries != 2 {
		t.Errorf("the two failed reads asked GitHub %q, want one GraphQL request each", rig.Github.Since(sent))
	}
	fail(false)
	unread.shown = true
	t.Run("the read after GitHub answers again", func(t *testing.T) { requireSameSnippet(t, rig.Handler, unread) })
}

func TestTheSnippetsReadOfASealedRepositoryAnswersAsItsReadersGitHubTokenAllows(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	rig.Connect(t, "bob", 11)
	rig.github.mu.Lock()
	rig.github.denied["ghu_bob"] = true
	rig.github.mu.Unlock()
	for _, read := range []snippetAtBothAddresses{
		{"granted", "alice", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12, true},
		{"refused", "bob", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12, false},
		{"no linked account", "header-only", apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12, false},
	} {
		t.Run(read.name, func(t *testing.T) { requireSameSnippet(t, rig.handlers[0], read) })
	}
}

func TestTheSnippetsReadRefusesABadRequestBeforeGitHubIsAsked(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	publicProjectNaming(t, rig, "OPEN", apitest.SnippetRepository)
	sent := rig.Github.Sent()
	const lines = "blob=main/main.go&from=1"
	for _, query := range []string{
		"from=1", "blob=main/main.go", "blob=main&from=1", "blob=main/../main.go&from=1", "blob=main/main.go&from=0", "blob=main/main.go&from=3&to=2",
	} {
		t.Run(query, func(t *testing.T) {
			ofRepository := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/repositories/"+apitest.SnippetRepository+"/snippet?"+query, nil, "alice")
			read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/snippets?repo="+apitest.SnippetRepository+"&"+query, nil, "alice")
			requireSameAnswer(t, ofRepository, read)
			if code, _ := testserver.RefusalOf(t, read); read.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("answered %d %s, want 400 INVALID_QUERY", read.Code, read.Body.String())
			}
		})
	}
	for query, repo := range map[string]string{
		lines:                              "",
		"repo=&" + lines:                   "",
		"repo=acme&" + lines:               "acme",
		"repo=/widgets&" + lines:           "/widgets",
		"repo=acme/widgets/extra&" + lines: "acme/widgets/extra",
		"repo=acme%20/widgets&" + lines:    "acme /widgets",
	} {
		t.Run(query, func(t *testing.T) {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/snippets?"+query, nil, "alice")
			want := fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, repo)
			if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" || text != want {
				t.Errorf("answered %d %s, want 400 INVALID_REPOSITORY %s", response.Code, response.Body.String(), want)
			}
			if cache := response.Header().Get("Cache-Control"); cache != "private, no-store" {
				t.Errorf("answered Cache-Control %q, want private, no-store, as the route's description says", cache)
			}
			unsigned := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/snippets?"+query, nil, "")
			if code, _ := testserver.RefusalOf(t, unsigned); unsigned.Code != http.StatusUnauthorized || code != "NO_IDENTITY" {
				t.Errorf("without a sign-in it answered %d %s, want 401 NO_IDENTITY", unsigned.Code, unsigned.Body.String())
			}
			if cache := unsigned.Header().Get("Cache-Control"); cache != "" {
				t.Errorf("without a sign-in it answered Cache-Control %q, want none, as the route's description says", cache)
			}
		})
	}
	older := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/repositories/acme%20x/widgets/snippet?"+lines, nil, "alice")
	if code, _ := testserver.RefusalOf(t, older); older.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" || older.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("the older address answered %d %s with Cache-Control %q, want 400 INVALID_REPOSITORY with private, no-store", older.Code, older.Body.String(), older.Header().Get("Cache-Control"))
	}
	if asked := rig.Github.Since(sent); len(asked) != 0 {
		t.Errorf("the refused reads asked GitHub %s, want nothing", strings.Join(asked, ", "))
	}
}

func TestTheSnippetReadsDeclareEachQueryKeyThatTheyRefuseARequestWithout(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	publicProjectNaming(t, rig, "OPEN", apitest.SnippetRepository)
	ofRepository := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12)
	targets := map[string]string{
		"/api/v1/repositories/{owner}/{repo}/snippet": strings.Replace(ofRepository, "/api/v2", "/api/v1", 1),
		"/api/v2/repositories/{owner}/{repo}/snippet": ofRepository,
		"/api/v2/snippets": apitest.SnippetsTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12),
	}
	routes := api.ServerRoutesForTest(testserver.DirectServer(rig.Deps))
	for pattern, target := range targets {
		t.Run(pattern, func(t *testing.T) {
			at := slices.IndexFunc(routes, func(route core.ApiRoute) bool { return route.Method == http.MethodGet && route.Pattern == pattern })
			if at < 0 {
				t.Fatal("the server serves no such route")
			}
			query, err := core.CompileV2Query(routes[at].Query)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range query.Fields {
				address, err := url.Parse(target)
				if err != nil {
					t.Fatal(err)
				}
				values := address.Query()
				values.Del(field.Key)
				address.RawQuery = values.Encode()
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address.String(), nil, "alice")
				if refused := response.Code == http.StatusBadRequest; refused != field.Required {
					t.Errorf("without %s it answers %d %s, and the contract says required: %t", field.Key, response.Code, response.Body.String(), field.Required)
				}
			}
		})
	}
}
