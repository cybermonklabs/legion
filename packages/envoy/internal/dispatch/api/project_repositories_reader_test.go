package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A verified service-account token is held to the routes of the list that names it whenever any
// list names an entry, whichever list that is, and is a caller on every route only while no list
// names any entry, and then only beside one bare issuer URL. The rows run on two lists: the readers
// list at its route, and a second list at a route of its own, the shape of DISPATCH_ACCESS_ACCOUNTS's
// row in serviceSubjectLists. The second list's subject, while the readers list is empty, is
// admitted at its own route alone.
// If this test fails because it is brittle, delete it.
func TestAListedSubjectIsHeldToItsOwnListsRoutes(t *testing.T) {
	t.Parallel()
	const (
		reader       = "system:serviceaccount:cipher:cipherd"
		account      = "system:serviceaccount:dispatch:envoy-broker"
		accountRoute = "GET /api/v2/access/person"
		otherRoute   = "GET /api/v1/whoami"
	)
	at := func(route string) context.Context {
		return context.WithValue(context.Background(), mountKey{}, &mount{name: route})
	}
	lists := func(readers, accounts []ServiceSubject) []serviceSubjectList {
		return []serviceSubjectList{{entries: readers, routes: projectRepositoriesRoutes}, {entries: accounts, routes: []string{accountRoute}}}
	}
	for _, c := range []struct {
		name              string
		readers, accounts []ServiceSubject
		issuer, subject   string
		route             string
		served            bool
	}{
		{"no list, one bare issuer: every route", nil, nil, "", account, otherRoute, true},
		{"no list, a named issuer: no route", nil, nil, "dispatch", account, otherRoute, false},
		{"a listed reader at its route", []ServiceSubject{{Subject: reader}}, nil, "", reader, projectRepositoriesRoute, true},
		{"a listed reader at another route", []ServiceSubject{{Subject: reader}}, nil, "", reader, otherRoute, false},
		{"an access account with no reader listed, at its route", nil, []ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, accountRoute, true},
		{"an access account with no reader listed, at another route", nil, []ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, otherRoute, false},
		{"an access account with no reader listed, at the readers' route", nil, []ServiceSubject{{Issuer: "dispatch", Subject: account}}, "dispatch", account, projectRepositoriesRoute, false},
		{"an unlisted subject of the one bare issuer while only accounts are listed", nil, []ServiceSubject{{Subject: account}}, "", reader, otherRoute, false},
		{"the access account from another issuer, at its route", nil, []ServiceSubject{{Issuer: "dispatch", Subject: account}}, "cipher", account, accountRoute, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := servesServiceToken(at(c.route), lists(c.readers, c.accounts), c.issuer, c.subject); got != c.served {
				t.Errorf("servesServiceToken(%s, %s/%s) = %t, want %t", c.route, c.issuer, c.subject, got, c.served)
			}
		})
	}
}

var walkWildcard = regexp.MustCompile(`\{[^}]*\}`)

func walkTarget(pattern string) string {
	return walkWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if wildcard == "{$}" {
			return ""
		}
		return "zz-walk"
	})
}

const walkRepositoriesRoute = "GET /api/v2/access/projects/{key}/repositories"

var walkAccessAnswerRoutes = []string{
	"GET /api/v1/projects/{key}/membership",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/v1/access/person",
	"GET /api/v2/access/person",
	"POST /api/v2/access/session-uses",
}

// While DISPATCH_PROJECT_REPOSITORY_READERS lists a subject, a verified service-account token is
// accepted only where its settings list it, each entry a subject of its issuer: a reader's on the
// project repositories route, an access account's (DISPATCH_ACCESS_ACCOUNTS) on the two access
// answers at both versions and on the session-use receiver, a subject both list on all six, and an
// unlisted subject's nowhere.
// Each reads a stored project through the routes it is admitted to, 200, and is 401 UNAUTHORIZED on
// the others. Sent to every other route the table mounts, test hooks and public routes included,
// and to the live socket, each token is 401 UNAUTHORIZED, the answer a bearer Dispatch does not
// know gets, before the route reads anything; the repositories route answers a key no project has
// 404 PROJECT_NOT_FOUND. In a deployment the reader is cipherd and the access account the secrets
// broker's, two subjects. Controls: drop the access accounts' row from serviceSubjectLists, and the
// access account's and the overlapping subject's answer reads are 401; add a route to
// accessAnswerRoutes, and the walk finds a route it does not list taking the access account's
// token. With both settings unset, a verified service-account token keeps today's answers, GET
// /api/v1/whoami naming its service and the live socket admitting it past its credential check.
func TestAServiceTokenIsAcceptedOnlyWhereItsSettingsListIt(t *testing.T) {
	t.Parallel()
	const (
		accessAccount = "system:serviceaccount:agent-secrets:broker"
		bothRoles     = "system:serviceaccount:ops:both-roles"
	)
	issuer := newServiceTokenIssuer(t)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t),
		projectRepositoryReaders: []ServiceSubject{{Subject: projectRepositoryReader}, {Subject: bothRoles}},
		accessAccounts:           []ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}},
	})
	createTestProject(t, handler, "SEEN")
	seedMember(t, database, deps, accessFull, "full", "")
	reads := map[string]string{
		walkRepositoriesRoute:                   "/api/v2/access/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership": "/api/v1/projects/SEEN/membership?person=" + accessFull,
		"GET /api/v2/projects/{key}/membership": "/api/v2/projects/SEEN/membership?person=" + accessFull,
		"GET /api/v1/access/person":             "/api/v1/access/person?person=" + accessFull,
		"GET /api/v2/access/person":             "/api/v2/access/person?person=" + accessFull,
	}
	for _, caller := range []struct {
		name, token string
		admitted    []string
	}{
		{"a reader alone", issuer.mintAs(t, projectRepositoryReader), []string{walkRepositoriesRoute}},
		{"an access account alone", issuer.mintAs(t, accessAccount), walkAccessAnswerRoutes},
		{"a subject both settings list", issuer.mintAs(t, bothRoles), append([]string{walkRepositoriesRoute}, walkAccessAnswerRoutes...)},
		{"an unlisted subject", issuer.mint(t, serviceTokenAudience), nil},
	} {
		t.Run(caller.name, func(t *testing.T) {
			for route, target := range reads {
				want := http.StatusUnauthorized
				if slices.Contains(caller.admitted, route) {
					want = http.StatusOK
				}
				if read := agentRequest(t, handler, http.MethodGet, target, nil, caller.token); read.Code != want {
					t.Errorf("%s reads %s: %d %s, want %d", caller.name, target, read.Code, firstLine(read.Body.String()), want)
				}
			}
			refused, admitted := 0, 0
			for _, route := range served.routes() {
				name := route.Method + " " + route.Pattern
				target := walkTarget(route.Pattern)
				response := agentRequest(t, handler, route.Method, target, nil, caller.token)
				code := refusalCode(response.Body.Bytes())
				if slices.Contains(caller.admitted, name) {
					admitted++
					if name == walkRepositoriesRoute && (response.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name()) {
						t.Errorf("%s at %s answered %d %s, want 404 PROJECT_NOT_FOUND", name, target, response.Code, response.Body.String())
					}
					if response.Code == http.StatusUnauthorized {
						t.Errorf("%s at %s answered %d %s, want the route to take the token", name, target, response.Code, firstLine(response.Body.String()))
					}
					continue
				}
				refused++
				if want, _, _ := codePair(route.Version, apicode.Unauthorized); response.Code != http.StatusUnauthorized || code != want {
					t.Errorf("%s at %s answered %d %s, want 401 %s", name, target, response.Code, firstLine(response.Body.String()), want)
				}
			}
			if admitted != len(caller.admitted) || refused == 0 {
				t.Fatalf("the walk sent %d routes that admit the token and %d others, want %d and the table's others", admitted, refused, len(caller.admitted))
			}
			live := agentRequest(t, handler, http.MethodGet, "/ws/live", nil, caller.token)
			if code := refusalCode(live.Body.Bytes()); live.Code != http.StatusUnauthorized || code != apicode.Unauthorized.V1Name() {
				t.Errorf("GET /ws/live answered %d %s, want 401 %s", live.Code, firstLine(live.Body.String()), apicode.Unauthorized.V1Name())
			}
		})
	}

	t.Run("the control: no subject listed", func(t *testing.T) {
		unset, _, _ := newTestServer(t, testServerOptions{oidc: issuer.verifier(t)})
		token := issuer.mint(t, serviceTokenAudience)
		whoami := agentRequest(t, unset, http.MethodGet, "/api/v1/whoami", nil, token)
		if answer := decodeBody[whoamiAnswer](t, whoami); whoami.Code != http.StatusOK || answer.Service == nil || *answer.Service != serviceTokenSubject {
			t.Errorf("GET /api/v1/whoami answered %d %s, want 200 naming its service %s", whoami.Code, whoami.Body.String(), serviceTokenSubject)
		}
		if live := agentRequest(t, unset, http.MethodGet, "/ws/live", nil, token); live.Code == http.StatusUnauthorized {
			t.Errorf("GET /ws/live answered %d %s, want the token past its credential check", live.Code, firstLine(live.Body.String()))
		}
	})
}

// TestAListedReaderReadsAPrivateProjectsRepositoriesUnderRowSecurity verifies that a listed
// repository reader receives a private project's complete repository list when row security hides
// that project, while missing projects stay generic and unlisted callers remain refused.
func TestAListedReaderReadsAPrivateProjectsRepositoriesUnderRowSecurity(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		oidc:                     issuer.verifier(t),
		projectRepositoryReaders: []ServiceSubject{{Subject: projectRepositoryReader}},
	})
	seedPrivateProjectIssues(t, handler, database)
	seedExec(t, database, "the private project's pull request head", `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key)
		values ('Acme/Heads', 1, '1111111111111111111111111111111111111111', 'open', 'PRIV-1')`)
	seedExec(t, database, "the private project's merged pull request", `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
		values ('acme/merged', 4, 'Merged', 'https://example.test/pull/4', 'alice', now(), 'PRIV-1')`)
	seedExec(t, database, "the private project's pull request link", `
		insert into issue_external_links (issue_key, url, kind)
		values ('PRIV-1', 'https://GitHub.com/Acme/Linked/pull/7', 'url')`)
	holdToProjects(t, database, map[string]string{
		"projects":               "key",
		"issues":                 "project_key",
		"pull_request_heads":     projectOfKey("issue_key"),
		"delivery_pull_requests": projectOfKey("issue_key"),
		"issue_external_links":   projectOfKey("issue_key"),
	})

	const target = "/api/v2/access/projects/PRIV/repositories"
	const wantBody = `{"project":"PRIV","repositories":["acme/gadgets","acme/heads","acme/linked","acme/merged","acme/widgets","other/thing"]}` + "\n"
	listed := issuer.mintAs(t, projectRepositoryReader)
	read := agentRequest(t, handler, http.MethodGet, target, nil, listed)
	if read.Code != http.StatusOK || read.Body.String() != wantBody {
		t.Fatalf("GET %s as listed reader answered %d %q, want 200 %q", target, read.Code, read.Body.String(), wantBody)
	}

	missing := agentRequest(t, handler, http.MethodGet, "/api/v2/access/projects/GONE/repositories", nil, listed)
	if code, _ := refusalOf(t, missing); missing.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name() {
		t.Errorf("GET missing project as listed reader answered %d %s, want 404 PROJECT_NOT_FOUND", missing.Code, missing.Body.String())
	}

	unlisted := agentRequest(t, handler, http.MethodGet, target, nil, issuer.mint(t, serviceTokenAudience))
	if code, _ := refusalOf(t, unlisted); unlisted.Code != http.StatusUnauthorized || code != apicode.Unauthorized.Name() {
		t.Errorf("GET %s as unlisted service token answered %d %s, want 401 UNAUTHORIZED", target, unlisted.Code, unlisted.Body.String())
	}
	if body := unlisted.Body.String(); strings.Contains(body, "acme/") || strings.Contains(body, "other/thing") {
		t.Errorf("unlisted refusal disclosed repositories: %s", body)
	}

	person := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if code, _ := refusalOf(t, person); person.Code != http.StatusForbidden || code != apicode.ProjectRepositoryReaderRequired.Name() {
		t.Errorf("GET %s as signed-in person answered %d %s, want 403 PROJECT_REPOSITORY_READER_REQUIRED", target, person.Code, person.Body.String())
	}
	if body := person.Body.String(); strings.Contains(body, "acme/") || strings.Contains(body, "other/thing") {
		t.Errorf("person refusal disclosed repositories: %s", body)
	}
}
