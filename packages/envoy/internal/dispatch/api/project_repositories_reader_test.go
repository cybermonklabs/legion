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

// Every route without an account-list rule refuses verified service tokens. The five routes
// with a rule make their own decisions, even when their configured list is empty.
func TestAServiceTokenIsAcceptedOnlyWhereItsSettingsListIt(t *testing.T) {
	t.Parallel()
	const (
		accessAccount = "system:serviceaccount:agent-secrets:broker"
		bothRoles     = "system:serviceaccount:ops:both-roles"
	)
	issuer := newServiceTokenIssuer(t)
	readers := []ServiceSubject{{Subject: projectRepositoryReader}, {Subject: bothRoles}}
	accounts := []ServiceSubject{{Subject: accessAccount}, {Subject: bothRoles}}
	callers := []struct{ name, token string }{
		{"reader", issuer.mintAs(t, projectRepositoryReader)},
		{"access-account", issuer.mintAs(t, accessAccount)},
		{"unlisted", issuer.mint(t, serviceTokenAudience)},
	}
	reads := map[string]string{
		walkRepositoriesRoute:                   "/api/v2/access/projects/SEEN/repositories",
		"GET /api/v1/projects/{key}/membership": "/api/v1/projects/SEEN/membership?person=" + accessFull,
		"GET /api/v2/projects/{key}/membership": "/api/v2/projects/SEEN/membership?person=" + accessFull,
		"GET /api/v1/access/person":             "/api/v1/access/person?person=" + accessFull,
		"GET /api/v2/access/person":             "/api/v2/access/person?person=" + accessFull,
	}
	for _, lists := range []struct {
		name              string
		readers, accounts []ServiceSubject
	}{
		{"no-lists", nil, nil},
		{"readers-only", readers, nil},
		{"access-accounts-only", nil, accounts},
		{"both-lists", readers, accounts},
	} {
		t.Run(lists.name, func(t *testing.T) {
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
				testHooks: true, oidc: issuer.verifier(t),
				projectRepositoryReaders: lists.readers,
				accessAccounts:           lists.accounts,
			})
			createTestProject(t, handler, "SEEN")
			seedMember(t, database, deps, accessFull, "full", "")
			routes := served.routes()
			walk := func(t *testing.T, token string, admitted []string) {
				t.Helper()
				check := func(method, target string, status int, want string) {
					t.Helper()
					response := agentRequest(t, handler, method, target, nil, token)
					if code := refusalCode(response.Body.Bytes()); response.Code != status || code != want {
						t.Fatalf("%s %s answered %d %s, want %d %s", method, target, response.Code, firstLine(response.Body.String()), status, want)
					}
				}
				check(http.MethodGet, "/api/v1/whoami", http.StatusUnauthorized, apicode.Unauthorized.V1Name())
				listed := 0
				for _, route := range routes {
					name := route.Method + " " + route.Pattern
					target, hasList := reads[name]
					if hasList {
						listed++
					} else {
						target = walkTarget(route.Pattern)
					}
					status, want := serviceTokenListRefusal(name)
					if slices.Contains(admitted, name) {
						status, want = http.StatusOK, ""
					}
					check(route.Method, target, status, want)
				}
				if listed != len(reads) || len(routes)-listed < 500 {
					t.Fatalf("walked %d routes with an account-list rule and %d others, want %d and the table's hundreds of others", listed, len(routes)-listed, len(reads))
				}
				check(http.MethodGet, "/ws/live", http.StatusUnauthorized, apicode.Unauthorized.V1Name())
				t.Logf("walked %d routes and /ws/live", len(routes))
			}
			for _, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					var admitted []string
					switch {
					case caller.name == "reader" && len(lists.readers) != 0:
						admitted = []string{walkRepositoriesRoute}
					case caller.name == "access-account" && len(lists.accounts) != 0:
						admitted = walkAccessAnswerRoutes
					}
					walk(t, caller.token, admitted)
				})
			}
			if len(lists.readers) != 0 && len(lists.accounts) != 0 {
				walk(t, issuer.mintAs(t, bothRoles), append([]string{walkRepositoriesRoute}, walkAccessAnswerRoutes...))
			}
		})
	}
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
