package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func coveredRepos(answer page[coveredRepository]) []string {
	repos := make([]string, 0, len(answer.Items))
	for _, item := range answer.Items {
		repos = append(repos, item.Repo)
	}
	return repos
}

func readCoveredRepositories(t *testing.T, handler http.Handler, target, token string) page[coveredRepository] {
	t.Helper()
	response := agentRequest(t, handler, http.MethodGet, target, nil, token)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as a service: %d %s", target, response.Code, response.Body.String())
	}
	return decodeBody[page[coveredRepository]](t, response)
}

func TestTheCoveredRepositoriesAreTheRepositoriesOfHeadsAndProjectDefaults(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, _ := newTestServer(t, testServerOptions{oidc: issuer.verifier(t)})
	writePullRequestHeads(t, database,
		pullRequestHead{repo: "Acme/Gadgets", number: 1, state: "open"},
		pullRequestHead{repo: "acme/gadgets", number: 2, state: "merged"},
		pullRequestHead{repo: "Zeta/Closed-Only", number: 3, state: "closed"},
		pullRequestHead{repo: "beta/merged-only", number: 4, state: "merged"},
		pullRequestHead{repo: "acme/Old-Widgets", number: 5, state: "open"},
		pullRequestHead{repo: "acme/widgets", number: 6, state: "closed"},
	)
	createTestProject(t, handler, "GADGETS", "OMEGA", "NODEFAULT", "OLDNAME")
	for _, project := range []struct{ key, repo string }{
		{"GADGETS", "acme/gadgets"}, {"OMEGA", "omega/defaults-only"}, {"OLDNAME", "acme/old-widgets"},
	} {
		seedExec(t, database, "the default repository of "+project.key, `update projects set default_repo = $1 where key = $2`, project.repo, project.key)
	}

	want := []string{"acme/gadgets", "acme/old-widgets", "acme/widgets", "beta/merged-only", "omega/defaults-only", "zeta/closed-only"}
	token := issuer.mint(t, serviceTokenAudience)
	for _, version := range []string{"/api/v2", "/api/v1"} {
		answer := readCoveredRepositories(t, handler, version+"/covered-repositories", token)
		if got := coveredRepos(answer); !slices.Equal(got, want) {
			t.Errorf("GET %s/covered-repositories = %q, want %q", version, got, want)
		}
		if answer.Total != len(want) || answer.Limit != 50 || answer.Offset != 0 {
			t.Errorf("GET %s/covered-repositories answered total %d, limit %d and offset %d, want %d, 50 and 0",
				version, answer.Total, answer.Limit, answer.Offset, len(want))
		}
	}
}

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
		if got := coveredRepos(answer); !slices.Equal(got, want) {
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
		refusal := decodeBody[QueryKeyUnknownBody](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != apicode.QueryKeyUnknown.Name() ||
			refusal.Key != "repo" || !slices.Equal(refusal.Declared, []string{"limit", "offset", "session"}) {
			t.Errorf("GET %s answered %d %s, want 400 QUERY_KEY_UNKNOWN naming repo and [limit offset session]",
				target, response.Code, response.Body.String())
		}
	}
}

func firstOf(repos []string) string {
	if len(repos) == 0 {
		return ""
	}
	return repos[0]
}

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
	writePullRequestHeads(t, database, pullRequestHead{repo: "acme/widgets", number: 1, state: "merged"})
	const target = "/api/v2/covered-repositories"
	broker := func(answer func(jkt string) ciphertoken.Introspection, token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			rig.broker.Says(token, answer(caller.jkt))
			return rig.serve(caller.presenting(t, http.MethodGet, target, token, nil))
		}
	}

	for _, test := range []struct {
		name   string
		call   func() *httptest.ResponseRecorder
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
			name:   "an account entry's broker token, naming a service and no person under the project scope named",
			call:   broker(personlessAccountToken, "a-token-of-an-account-entry"),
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
			name:   "the broker token of a machine nobody signed in on, naming a service under the project scope person",
			call:   broker(serviceOnlyToken, "a-token-of-a-machine-nobody-signed-in-on"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "a job's broker token, naming a service and no person under the project scope named with its one project",
			call:   broker(liveJobNamedToken, "a-token-of-a-named-job"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "a job's broker token, naming a service and no person under the project scope public",
			call: broker(func(jkt string) ciphertoken.Introspection {
				return liveJobPublicToken(jkt)
			}, "a-token-of-a-public-job"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "the read entry's broker token, naming a service and no person under the project scope none",
			call:   broker(readOnlyToken, "a-token-of-the-read-entry"),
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
				answer := decodeBody[page[coveredRepository]](t, response)
				if got, want := coveredRepos(answer), []string{privateRepo, "acme/widgets"}; !slices.Equal(got, want) {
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
	t.Run("provesServiceAlone checks ServiceAccount by value, not pointer identity", func(t *testing.T) {
		service := serviceTokenSubject
		copied := *serviceAccountCredential
		if !provesServiceAlone(model.Actor{Service: &service, Credential: &copied}) {
			t.Error("provesServiceAlone refused a value-copied Credential{ServiceAccount: true}")
		}
		if provesServiceAlone(model.Actor{Service: &service, Credential: &model.Credential{}}) {
			t.Error("provesServiceAlone admitted a zero Credential{} paired with a Service")
		}
		if provesServiceAlone(model.Actor{Service: &service, Credential: scopelessCredential}) {
			t.Error("provesServiceAlone admitted scopelessCredential paired with a Service")
		}
	})
}

func TestTheCoveredRepositoriesUseTheirDeclaredOwnerRuleUnderRowSecurity(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t)})
	handler, database := rig.handler, rig.database
	const privateKey, privateDefault, privateHead = "COVERT", "acme/covert-default", "acme/covert-head"
	wantStatus(t, "create private project", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": privateKey, "name": "Covert project",
	}, "alice"), http.StatusCreated)
	seedExec(t, database, "set private project default repository", `
		update projects set owner = 'alice', visibility = 'private', default_repo = $1 where key = $2
	`, privateDefault, privateKey)
	writePullRequestHeads(t, database,
		pullRequestHead{repo: privateHead, number: 1, state: "open"},
		pullRequestHead{repo: "acme/widgets", number: 2, state: "merged"},
	)
	seedExec(t, database, "install restrictive pull_request_heads policy for the request role", `
		alter table public.pull_request_heads enable row level security;
		create policy test_hide_covered_heads on public.pull_request_heads as restrictive to dispatch_app using (false) with check (false);
	`)

	requests := storetest.Request(t, database)
	viewerCtx := store.WithViewer(t.Context(), store.Viewer{Open: true})
	plainNames, err := specFormStrings(viewerCtx, requests.Pool, coveredRepositoriesStatement)
	if err != nil {
		t.Fatalf("plain request-role read of covered repositories: %v", err)
	}
	if slices.Contains(plainNames, privateHead) || slices.Contains(plainNames, "acme/widgets") {
		t.Fatalf("plain request-role read without owner rule saw %q, want no repository of a pull request head", plainNames)
	}
	undeclared := store.WithOwnerRules(viewerCtx, "GET /api/v2/covered-repositories", nil)
	if _, err := (&server{deps: Deps{Store: requests}}).coveredRepositories(undeclared); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("coveredRepositories without route declaration = %v, want ErrOwnerRuleNotDeclared", err)
	}

	want := []string{privateDefault, privateHead, "acme/widgets"}
	serviceToken := issuer.mint(t, serviceTokenAudience)
	caller := newBrokerCaller(t)
	const accountToken = "covered-repos-account-token"
	rig.broker.Says(accountToken, personlessAccountToken(caller.jkt))

	for _, version := range []string{"/api/v2", "/api/v1"} {
		target := version + "/covered-repositories"
		serviceAns := readCoveredRepositories(t, handler, target, serviceToken)
		if got := coveredRepos(serviceAns); !slices.Equal(got, want) {
			t.Errorf("GET %s as service account = %q, want %q", target, got, want)
		}
		accountResp := rig.serve(caller.presenting(t, http.MethodGet, target, accountToken, nil))
		if accountResp.Code != http.StatusOK {
			t.Fatalf("GET %s as personless account = %d %s", target, accountResp.Code, accountResp.Body.String())
		}
		if got := coveredRepos(decodeBody[page[coveredRepository]](t, accountResp)); !slices.Equal(got, want) {
			t.Errorf("GET %s as personless account = %q, want %q", target, got, want)
		}
		refused := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.ServiceCallerRequired.Name() {
			t.Errorf("GET %s as person = %d %s, want 403 SERVICE_CALLER_REQUIRED", target, refused.Code, refused.Body.String())
		}
	}
}
