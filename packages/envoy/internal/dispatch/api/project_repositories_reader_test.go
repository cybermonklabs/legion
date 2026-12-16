package api

import (
	"encoding/json"
	"net/http"
	"regexp"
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

// A listed reader's verified service-account token is accepted on the two project repositories
// routes alone. Sent to every other route the table mounts, test hooks and public routes
// included, it is 401 UNAUTHORIZED, the answer a bearer Dispatch does not know gets, before the
// route reads anything; at the two it reaches the handler, which answers a key no project has
// 404 PROJECT_NOT_FOUND. The control: an unlisted subject's token keeps today's answer on an
// authAny route, GET /api/v1/whoami naming its service, where the listed subject's is refused.
func TestAListedReadersTokenIsRefusedOnEveryOtherRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t), projectRepositoryReaders: []string{projectRepositoryReader},
	})
	reader := issuer.mintAs(t, projectRepositoryReader)
	allowed := map[string]bool{
		"GET /api/v1/access/projects/{key}/repositories": true,
		"GET /api/v2/access/projects/{key}/repositories": true,
	}
	refused, admitted := 0, 0
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		target := walkTarget(route.Pattern)
		response := agentRequest(t, handler, route.Method, target, nil, reader)
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if allowed[name] {
			admitted++
			if response.Code != http.StatusNotFound || refusal.Code != apicode.ProjectNotFound.Name() {
				t.Errorf("%s at %s answered the listed reader %d %s, want 404 PROJECT_NOT_FOUND", name, target, response.Code, response.Body.String())
			}
			continue
		}
		refused++
		if code, _, _ := codePair(route.Version, apicode.Unauthorized); response.Code != http.StatusUnauthorized || refusal.Code != code {
			t.Errorf("%s at %s answered the listed reader %d %s, want 401 %s", name, target, response.Code, firstLine(response.Body.String()), code)
		}
	}
	if admitted != len(allowed) || refused < 500 {
		t.Fatalf("the walk sent %d routes the reader and %d others, want the %d reader routes and the table's hundreds of others", admitted, refused, len(allowed))
	}

	whoami := agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, issuer.mint(t, serviceTokenAudience))
	if answer := decodeBody[whoamiAnswer](t, whoami); whoami.Code != http.StatusOK || answer.Service == nil || *answer.Service != serviceTokenSubject {
		t.Errorf("GET /api/v1/whoami answered an unlisted subject's token %d %s, want 200 naming its service %s", whoami.Code, whoami.Body.String(), serviceTokenSubject)
	}
}
