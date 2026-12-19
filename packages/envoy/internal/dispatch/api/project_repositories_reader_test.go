package api

import (
	"context"
	"net/http"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A verified service-account token is held to the routes of the list that names it whenever any
// list names an entry, whichever list that is, and is a caller on every route only while no list
// names any entry, and then only beside one bare issuer URL. The rows run on two lists: the readers
// list at its route, and a second list at a route of its own, the shape DISPATCH_ACCESS_ACCOUNTS
// takes when the second of cybermonklabs/legion#10079 and #9681 to merge adds its row to
// serviceSubjectLists. The second list's subject, while the readers list is empty, is admitted at
// its own route alone.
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
// accepted only as that subject of its issuer, and only on the project repositories route. Sent to
// every route the table mounts, test hooks and public routes included, and to the live socket, the
// listed subject's token is 401 UNAUTHORIZED, the answer a bearer Dispatch does not know gets, before
// the route reads anything, but at GET /api/v2/access/projects/{key}/repositories, whose handler
// answers a key no project has 404 PROJECT_NOT_FOUND; an unlisted subject's token is that 401 on
// every route, the project repositories route and the live socket included. The control: with the
// setting unset, a verified service-account token keeps today's answers, GET /api/v1/whoami naming
// its service and the live socket admitting it past its credential check.
func TestAListedReadersTokenIsRefusedOnEveryOtherRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t), projectRepositoryReaders: []ServiceSubject{{Subject: projectRepositoryReader}},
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
			// 400 sits below the route table of either build, since the test hooks only add routes,
			// so the floor holds with the hooks on or off and still fails a walk that missed most of
			// the table.
			if wantAdmitted := map[bool]int{true: 1, false: 0}[caller.admitted]; admitted != wantAdmitted || refused < 400 {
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
