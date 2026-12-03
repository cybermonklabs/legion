package api

// covered_repositories_test.go holds GET /api/v2/covered-repositories (covered_repositories.go) to
// R4 and R5 of dispatch://INFRA-7392/spec: the set is every repository of a stored pull request
// head, in any state, and every project's default repository, each in lower case and under its
// canonical name, sorted and paged; and only a caller that proves a service and no person reads
// it.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// coveredRepositoriesAnswer is the page the route answers, as a client decodes it.
type coveredRepositoriesAnswer struct {
	Items []struct {
		Repo string `json:"repo"`
	} `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// repos is the page's repositories in the order it answers them.
func (answer coveredRepositoriesAnswer) repos() []string {
	repos := make([]string, 0, len(answer.Items))
	for _, item := range answer.Items {
		repos = append(repos, item.Repo)
	}
	return repos
}

// seedCoveredHead stores the head of repo#number in state, as an event or a reconcile stores one.
func seedCoveredHead(t *testing.T, database *store.Store, repo string, number int, state string) {
	t.Helper()
	seedExec(t, database, fmt.Sprintf("the %s head of %s#%d", state, repo, number), `
		insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, $4)
	`, repo, number, fmt.Sprintf("%040d", number), state)
}

// seedCoveredProject makes the project key as alice, with repo as its default repository, or with
// none where repo is empty. The default is written by SQL, as a build before the rename rule wrote
// one, so a test can store a name a rename pair renames away.
func seedCoveredProject(t *testing.T, handler http.Handler, database *store.Store, key, repo string) {
	t.Helper()
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project %s: %d %s", key, created.Code, created.Body.String())
	}
	if repo != "" {
		seedExec(t, database, "the default repository of "+key, `update projects set default_repo = $1 where key = $2`, repo, key)
	}
}

// readCoveredRepositories reads target with token, a verified service-account token, and fails t
// unless the route answers 200.
func readCoveredRepositories(t *testing.T, handler http.Handler, target, token string) coveredRepositoriesAnswer {
	t.Helper()
	response := agentRequest(t, handler, http.MethodGet, target, nil, token)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as a service: %d %s", target, response.Code, response.Body.String())
	}
	return decodeBody[coveredRepositoriesAnswer](t, response)
}

// The covered repositories are the distinct repositories of the stored heads, open, merged and
// closed alike, and of the projects' default repositories, a project with none adding nothing.
// Each is answered once, in lower case and under the new name of its rename pair, sorted by name:
// Acme/Gadgets, a head, and acme/gadgets, another head and a project's default, are one
// repository; acme/Old-Widgets, a head, and acme/old-widgets, a default a build before the rename
// rule stored, are acme/widgets, which a closed head names too; beta/merged-only and
// zeta/closed-only are named by a merged and a closed head alone, and omega/defaults-only by a
// default alone.
func TestTheCoveredRepositoriesAreTheRepositoriesOfHeadsAndProjectDefaults(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, _ := newTestServer(t, testServerOptions{
		oidc:    issuer.verifier(t),
		renames: refs.NewRenames([]store.RepoRename{{From: "acme/old-widgets", To: "acme/widgets"}}),
	})
	seedCoveredHead(t, database, "Acme/Gadgets", 1, "open")
	seedCoveredHead(t, database, "acme/gadgets", 2, "merged")
	seedCoveredHead(t, database, "Zeta/Closed-Only", 3, "closed")
	seedCoveredHead(t, database, "beta/merged-only", 4, "merged")
	seedCoveredHead(t, database, "acme/Old-Widgets", 5, "open")
	seedCoveredHead(t, database, "acme/widgets", 6, "closed")
	seedCoveredProject(t, handler, database, "GADGETS", "acme/gadgets")
	seedCoveredProject(t, handler, database, "OMEGA", "omega/defaults-only")
	seedCoveredProject(t, handler, database, "NODEFAULT", "")
	seedCoveredProject(t, handler, database, "OLDNAME", "acme/old-widgets")

	want := []string{"acme/gadgets", "acme/widgets", "beta/merged-only", "omega/defaults-only", "zeta/closed-only"}
	token := issuer.mint(t, serviceTokenAudience)
	for _, version := range []string{"/api/v2", "/api/v1"} {
		answer := readCoveredRepositories(t, handler, version+"/covered-repositories", token)
		if got := answer.repos(); !slices.Equal(got, want) {
			t.Errorf("GET %s/covered-repositories = %q, want %q", version, got, want)
		}
		if answer.Total != len(want) || answer.Limit != 50 || answer.Offset != 0 {
			t.Errorf("GET %s/covered-repositories answered total %d, limit %d and offset %d, want %d, 50 and 0",
				version, answer.Total, answer.Limit, answer.Offset, len(want))
		}
	}
}

// The covered repositories page as every list of /api/v2 does: 50 where the request names no
// limit, any limit from 1 to 200, an offset of 0 or more, and an offset past the end answers no
// item and the whole total. A limit of 0 or 201, or one that is no integer, is 400 INVALID_LIMIT, a
// negative offset 400 INVALID_OFFSET, and a key the route does not declare 400 QUERY_KEY_UNKNOWN
// naming it and the keys the route declares, limit and offset and the session every route of the
// decoder takes, at /api/v1 as at /api/v2.
func TestTheCoveredRepositoriesPageByLimitAndOffsetAndRefuseAnUnknownKey(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, _ := newTestServer(t, testServerOptions{oidc: issuer.verifier(t)})
	const stored = 205
	seedExec(t, database, "205 open heads, one repository each", `
		insert into pull_request_heads (repo, number, head_sha, state)
		select format('owner/repo-%s', lpad(n::text, 3, '0')), n, lpad(n::text, 40, '0'), 'open'
		from generate_series(1, $1::int) n
	`, stored)
	repo := func(n int) string { return fmt.Sprintf("owner/repo-%03d", n) }
	token := issuer.mint(t, serviceTokenAudience)

	for _, page := range []struct {
		query                string
		limit, offset, first int
		count                int
	}{
		{query: "", limit: 50, offset: 0, first: 1, count: 50},
		{query: "?limit=200", limit: 200, offset: 0, first: 1, count: 200},
		{query: "?limit=1&offset=7", limit: 1, offset: 7, first: 8, count: 1},
		{query: "?limit=10&offset=200", limit: 10, offset: 200, first: 201, count: 5},
		{query: "?offset=205", limit: 50, offset: 205, count: 0},
		{query: "?offset=1000", limit: 50, offset: 1000, count: 0},
	} {
		target := "/api/v2/covered-repositories" + page.query
		answer := readCoveredRepositories(t, handler, target, token)
		if answer.Items == nil {
			t.Errorf("GET %s answered items null, want an array", target)
		}
		want := make([]string, 0, page.count)
		for n := page.first; n < page.first+page.count; n++ {
			want = append(want, repo(n))
		}
		if got := answer.repos(); !slices.Equal(got, want) {
			t.Errorf("GET %s = %d repositories %q…, want %d from %q", target, len(got), firstOf(got), len(want), firstOf(want))
		}
		if answer.Total != stored || answer.Limit != page.limit || answer.Offset != page.offset {
			t.Errorf("GET %s answered total %d, limit %d and offset %d, want %d, %d and %d",
				target, answer.Total, answer.Limit, answer.Offset, stored, page.limit, page.offset)
		}
	}

	for _, refused := range []struct {
		query string
		code  apicode.Code
	}{
		{"?limit=0", apicode.InvalidLimit},
		{"?limit=201", apicode.InvalidLimit},
		{"?limit=ten", apicode.InvalidLimit},
		{"?offset=-1", apicode.InvalidOffset},
	} {
		target := "/api/v2/covered-repositories" + refused.query
		response := agentRequest(t, handler, http.MethodGet, target, nil, token)
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code.Name() {
			t.Errorf("GET %s answered %d %s, want 400 %s", target, response.Code, response.Body.String(), refused.code.Name())
		}
	}

	for _, version := range []string{"/api/v2", "/api/v1"} {
		target := version + "/covered-repositories?repo=acme/widgets"
		response := agentRequest(t, handler, http.MethodGet, target, nil, token)
		refusal := decodeBody[queryKeyUnknownBody](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != apicode.QueryKeyUnknown.Name() ||
			refusal.Key != "repo" || !slices.Equal(refusal.Declared, []string{"limit", "offset", "session"}) {
			t.Errorf("GET %s answered %d %s, want 400 QUERY_KEY_UNKNOWN naming repo and [limit offset session]",
				target, response.Code, response.Body.String())
		}
	}
}

// firstOf is the first of repos, or nothing, for a failure's message.
func firstOf(repos []string) string {
	if len(repos) == 0 {
		return ""
	}
	return repos[0]
}

// The route answers a caller that proves a service and no person, and no other (R5): a verified
// service-account token and a broker-issued token that names a service and no person read the
// set, which holds a private project's default repository; a person signed in at a browser, a
// personal token, a session's broker token acting for its person and the deployment's shared token
// are each 403 SERVICE_CALLER_REQUIRED, and a request with no credential is 401 NO_IDENTITY, as on
// every route. No refusal names the private project: not its key, its name or its repository.
func TestTheCoveredRepositoriesRefuseACallerThatProvesNoService(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t)})
	handler, database := rig.handler, rig.database
	const privateKey, privateName, privateRepo = "COVERT", "Covert launch", "acme/covert-launch"
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": privateKey, "name": privateName,
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the private project: %d %s", created.Code, created.Body.String())
	}
	seedExec(t, database, "the private project's owner, visibility and default repository", `
		update projects set owner = 'alice', visibility = 'private', default_repo = $1 where key = $2
	`, privateRepo, privateKey)
	seedCoveredHead(t, database, "acme/widgets", 1, "merged")
	const target = "/api/v2/covered-repositories"
	broker := func(answer func(jkt string) ciphertoken.Introspection, token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			rig.broker.Says(token, answer(caller.jkt))
			return rig.serve(caller.presenting(t, http.MethodGet, target, token, nil))
		}
	}

	for _, test := range []struct {
		name string
		call func() *httptest.ResponseRecorder
		// status is the answer's status, and code its refusal's code where it refuses.
		status int
		code   apicode.Code
	}{
		{
			name: "a verified service-account token",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, target, nil, issuer.mint(t, serviceTokenAudience))
			},
			status: http.StatusOK,
		},
		{
			name:   "a broker-issued token that names a service and no person",
			call:   broker(personlessAccountToken, "a-token-naming-a-service"),
			status: http.StatusOK,
		},
		{
			name: "a person signed in at a browser",
			call: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			},
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "a personal token",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, target, nil, personalTokenHolding(t, database, model.ScopePerson))
			},
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "a session's broker token, acting for its person",
			call:   broker(liveNamedToken, "a-token-acting-for-a-person"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "the deployment's shared agent token",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
			},
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "no credential",
			call: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, target, nil, "")
			},
			status: http.StatusUnauthorized, code: apicode.NoIdentity,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := test.call()
			if response.Code != test.status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), test.status)
			}
			body := response.Body.String()
			if test.status == http.StatusOK {
				answer := decodeBody[coveredRepositoriesAnswer](t, response)
				if got, want := answer.repos(), []string{privateRepo, "acme/widgets"}; !slices.Equal(got, want) {
					t.Fatalf("answered %q, want %q", got, want)
				}
				return
			}
			if code, _ := refusalOf(t, response); code != test.code.Name() {
				t.Fatalf("answered %d %s, want %d %s", response.Code, body, test.status, test.code.Name())
			}
			for _, named := range []string{privateKey, privateName, privateRepo, strings.ToLower(privateKey)} {
				if strings.Contains(body, named) {
					t.Errorf("the refusal %s names the private project (%q)", body, named)
				}
			}
		})
	}
}
