package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestServiceTokenRoutingLeavesAdmissionToTheListedRoutes(t *testing.T) {
	t.Parallel()
	const (
		accountRoute = "GET /api/v2/access/person"
		otherRoute   = "GET /api/v1/whoami"
	)
	at := func(route string) context.Context {
		return context.WithValue(context.Background(), mountKey{}, &mount{name: route})
	}
	for _, c := range []struct {
		name   string
		route  string
		served bool
	}{
		{"a route with no list", otherRoute, false},
		{"the repositories route", projectRepositoriesRoute, true},
		{"an access answer", accountRoute, true},
		{"a request with no API mount", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := servesServiceToken(at(c.route)); got != c.served {
				t.Errorf("servesServiceToken(%s) = %t, want %t", c.route, got, c.served)
			}
		})
	}
}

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

// Keep the expected routes independent of the production lists so the walk catches an extra mount.
const walkRepositoriesRoute = "GET /api/v2/access/projects/{key}/repositories"

var walkAccessAnswerRoutes = []string{
	"GET /api/v1/projects/{key}/membership",
	"GET /api/v2/projects/{key}/membership",
	"GET /api/v1/access/person",
	"GET /api/v2/access/person",
}

// Walk every registered API route with each combination of list membership. A listed route
// decides admission by its own list; a route without a list refuses the token before reading it.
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
				status, want := http.StatusOK, ""
				if !slices.Contains(caller.admitted, route) {
					status, want = serviceTokenListRefusal(route)
				}
				read := agentRequest(t, handler, http.MethodGet, target, nil, caller.token)
				if code := refusalCode(read.Body.Bytes()); read.Code != status || code != want {
					t.Errorf("%s reads %s: %d %s, want %d %s", caller.name, target, read.Code, firstLine(read.Body.String()), status, want)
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
				if status, want := serviceTokenListRefusal(name); response.Code != status || code != want {
					t.Errorf("%s at %s answered %d %s, want %d %s", name, target, response.Code, firstLine(response.Body.String()), status, want)
				}
			}
			if admitted != len(caller.admitted) || refused < 500 {
				t.Fatalf("the walk sent %d routes that admit the token and %d others, want %d and the table's hundreds of others", admitted, refused, len(caller.admitted))
			}
			live := agentRequest(t, handler, http.MethodGet, "/ws/live", nil, caller.token)
			if code := refusalCode(live.Body.Bytes()); live.Code != http.StatusUnauthorized || code != apicode.Unauthorized.V1Name() {
				t.Errorf("GET /ws/live answered %d %s, want 401 %s", live.Code, firstLine(live.Body.String()), apicode.Unauthorized.V1Name())
			}
		})
	}

	t.Run("neither list names a subject", func(t *testing.T) {
		unset, _, _ := newTestServer(t, testServerOptions{oidc: issuer.verifier(t)})
		token := issuer.mint(t, serviceTokenAudience)
		for _, path := range []string{"/api/v1/whoami", "/api/v2", "/ws/live"} {
			requireServiceTokenRefused(t, agentRequest(t, unset, http.MethodGet, path, nil, token))
		}
	})
}

func serviceTokenListRefusal(route string) (int, string) {
	switch {
	case route == walkRepositoriesRoute:
		return http.StatusForbidden, apicode.ProjectRepositoryReaderRequired.Name()
	case slices.Contains(walkAccessAnswerRoutes, route):
		return http.StatusForbidden, apicode.AccessAccountRequired.Name()
	default:
		return http.StatusUnauthorized, apicode.Unauthorized.Name()
	}
}
