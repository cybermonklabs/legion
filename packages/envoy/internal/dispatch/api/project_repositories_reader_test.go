package api

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// walkWildcard is a wildcard of a route's pattern: {name}, {name...} or {$}.
var walkWildcard = regexp.MustCompile(`\{[^}]*\}`)

// walkTarget is a path pattern names, each wildcard filled with a value no stored object has and
// no literal segment of the table spells, and {$} with nothing.
func walkTarget(pattern string) string {
	return walkWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if wildcard == "{$}" {
			return ""
		}
		return "zz-walk"
	})
}

// While DISPATCH_PROJECT_REPOSITORY_READERS lists a subject, a verified service-account token is
// accepted only as that subject, and only on the project repositories route. Sent to every route
// the table mounts, test hooks and public routes included, and to the live socket, the listed
// subject's token is 401 UNAUTHORIZED, the answer a bearer Dispatch does not know gets, before
// the route reads anything, but at GET /api/v2/access/projects/{key}/repositories, whose handler
// answers a key no project has 404 PROJECT_NOT_FOUND; an unlisted subject's token is that 401 on
// every route, the project repositories route and the live socket included. The control: with the
// setting unset, a verified service-account token keeps today's answers, GET /api/v1/whoami naming
// its service and the live socket admitting it past its credential check.
func TestAListedReadersTokenIsRefusedOnEveryOtherRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t), projectRepositoryReaders: []string{projectRepositoryReader},
	})
	const readerRoute = "GET /api/v2/access/projects/{key}/repositories"
	for _, caller := range []struct {
		name, token string
		admitted    bool
	}{
		{"the listed subject", issuer.mintAs(t, projectRepositoryReader), true},
		{"an unlisted subject", issuer.mint(t, serviceTokenAudience), false},
	} {
		t.Run(caller.name, func(t *testing.T) {
			refused, admitted := 0, 0
			for _, route := range served.routes() {
				name := route.Method + " " + route.Pattern
				target := walkTarget(route.Pattern)
				response := agentRequest(t, handler, route.Method, target, nil, caller.token)
				code := refusalCode(response.Body.Bytes())
				if name == readerRoute && caller.admitted {
					admitted++
					if response.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name() {
						t.Errorf("%s at %s answered %d %s, want 404 PROJECT_NOT_FOUND", name, target, response.Code, response.Body.String())
					}
					continue
				}
				refused++
				if want, _, _ := codePair(route.Version, apicode.Unauthorized); response.Code != http.StatusUnauthorized || code != want {
					t.Errorf("%s at %s answered %d %s, want 401 %s", name, target, response.Code, firstLine(response.Body.String()), want)
				}
			}
			if wantAdmitted := map[bool]int{true: 1, false: 0}[caller.admitted]; admitted != wantAdmitted || refused < 500 {
				t.Fatalf("the walk sent %d routes that admit the token and %d others, want %d and the table's hundreds of others", admitted, refused, wantAdmitted)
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

// A subject both DISPATCH_PROJECT_REPOSITORY_READERS and DISPATCH_ACCESS_ACCOUNTS list reads what
// each setting gives it, and nothing more: its verified service-account token reads the project
// repositories and both access answers, the membership answer and the person answer at both
// versions; every other route the table mounts, test hooks and public routes included, and the
// live socket, answer it 401 UNAUTHORIZED before the route reads anything, as a bearer Dispatch
// does not know. (In a deployment the reader is cipherd and the access account the secrets
// broker's, two subjects; one subject in both lists holds both clauses of servesServiceToken.)
// Control: drop the access-account clause from servesServiceToken, and the membership read is 401.
func TestTheBrokersAccountReadsTheAccessAnswersAndTheRepositories(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t),
		projectRepositoryReaders: []string{projectRepositoryReader}, accessAccounts: []string{projectRepositoryReader},
	})
	createTestProject(t, handler, "SEEN")
	seedMember(t, database, deps, accessFull, "full", "")
	token := issuer.mintAs(t, projectRepositoryReader)
	reads := []string{"/api/v2/access/projects/SEEN/repositories"}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reads = append(reads, version+"/projects/SEEN/membership?person="+accessFull, version+"/access/person?person="+accessFull)
	}
	for _, target := range reads {
		if read := agentRequest(t, handler, http.MethodGet, target, nil, token); read.Code != http.StatusOK {
			t.Errorf("the broker's account reads %s: %d %s, want 200", target, read.Code, firstLine(read.Body.String()))
		}
	}
	admitted := append([]string{projectRepositoriesRoute}, accessAnswerRoutes...)
	refused := 0
	for _, route := range served.routes() {
		if slices.Contains(admitted, route.Method+" "+route.Pattern) {
			continue
		}
		refused++
		target := walkTarget(route.Pattern)
		response := agentRequest(t, handler, route.Method, target, nil, token)
		if want, _, _ := codePair(route.Version, apicode.Unauthorized); response.Code != http.StatusUnauthorized || refusalCode(response.Body.Bytes()) != want {
			t.Errorf("%s %s at %s answered %d %s, want 401 %s", route.Method, route.Pattern, target, response.Code, firstLine(response.Body.String()), want)
		}
	}
	if refused < 500 {
		t.Fatalf("the walk sent %d routes besides the five the broker's account reads, want the table's hundreds", refused)
	}
	live := agentRequest(t, handler, http.MethodGet, "/ws/live", nil, token)
	if code := refusalCode(live.Body.Bytes()); live.Code != http.StatusUnauthorized || code != apicode.Unauthorized.V1Name() {
		t.Errorf("GET /ws/live answered %d %s, want 401 %s", live.Code, firstLine(live.Body.String()), apicode.Unauthorized.V1Name())
	}
}
