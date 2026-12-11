package api

import (
	"slices"
	"testing"
)

// TestEveryRowThatSettlesWhatAPersonSettlesNeedsApprove holds each route that settles what only
// the person settles to approve alone in its declaration. The refusal test walks whatever
// rows name approve, so a row that stops naming it leaves that walk and the test still passes.
// The missing scope check could admit a broker token that does not hold approve.
// This pins the rows themselves: a review, a decision's Keep, a credential's approve, deny and
// machine lookup, the revoke of a credential grant, a machine login and a sign-in, and a personal
// token's mint, change and revoke. Each is pinned at /api/v1 (its declaration's OAuthScopes) and
// at the /api/v2 route that answers it, on that row's own scopes or, for the decision a credential
// request's state sets, on that state's one rule (its Authorities), with no whole-route gate.
func TestEveryRowThatSettlesWhatAPersonSettlesNeedsApprove(t *testing.T) {
	t.Parallel()
	want := routeScopeSet{"approve"}
	for _, name := range []string{
		"POST /api/v1/artifacts/{id}/reviews",
		"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
		"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
		"POST /api/v1/credential-requests/{id}/approve",
		"POST /api/v1/credential-requests/{id}/deny",
		"POST /api/v1/credential-requests/machine-lookup",
		"POST /api/v1/credential-grants/{id}/revoke",
		"POST /api/v1/machine-logins/{id}/revoke",
		"POST /api/v1/signins/{id}/revoke",
		"POST /api/v1/me/agent-tokens",
		"PATCH /api/v1/me/agent-tokens/{id}",
		"DELETE /api/v1/me/agent-tokens/{id}",
	} {
		route, declared := declaredRoute(name)
		scopes := route.OAuthScopes
		if !declared || !slices.Equal(scopes, want) {
			t.Errorf("%s names the scopes %v (declared=%t), want exactly %v",
				name, scopes, declared, want)
		}
	}

	served := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		served[route.Method+" "+route.Pattern] = route
	}
	for _, row := range []struct {
		// name is the /api/v2 route, and state the value of its body's state that needs approve,
		// empty for a route whose own scopes need it.
		name, state string
	}{
		{"POST /api/v2/artifacts/{id}/reviews", ""},
		{"PUT /api/v2/issues/{key}/decisions/{block_id}/state", ""},
		{"PUT /api/v2/credential-requests/{id}/state", "approved"},
		{"PUT /api/v2/credential-requests/{id}/state", "denied"},
		{"POST /api/v2/machine-login-lookups", ""},
		{"DELETE /api/v2/credential-grants/{id}", ""},
		{"DELETE /api/v2/machine-logins/{id}", ""},
		{"DELETE /api/v2/me/signins/{id}", ""},
		{"POST /api/v2/me/agent-tokens", ""},
		{"PATCH /api/v2/me/agent-tokens/{id}", ""},
		{"DELETE /api/v2/me/agent-tokens/{id}", ""},
	} {
		route, mounted := served[row.name]
		if !mounted {
			t.Errorf("%s is no route the table mounts", row.name)
			continue
		}
		if row.state == "" {
			if !slices.Equal(route.OAuthScopes, want) {
				t.Errorf("%s names the scopes %v, want exactly %v", row.name, route.OAuthScopes, want)
			}
			continue
		}
		if len(route.OAuthScopes) != 0 {
			t.Errorf("%s names the whole-route scopes %v, want none: each state has its own authority",
				row.name, route.OAuthScopes)
		}
		matches := 0
		for _, rule := range route.Authorities {
			if rule.Where.In != partBody || rule.Where.Name != "state" || rule.Value != row.state {
				continue
			}
			matches++
			if rule.Absent || !slices.Equal(rule.Scopes, want) {
				t.Errorf("%s state %s declares the rule %+v, want that state's presence to require exactly %v",
					row.name, row.state, rule, want)
			}
		}
		if matches != 1 {
			t.Errorf("%s declares %d rules for state %s, want exactly one requiring %v: %+v",
				row.name, matches, row.state, want, route.Authorities)
		}
	}
}
