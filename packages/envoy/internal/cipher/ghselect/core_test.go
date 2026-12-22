package ghselect

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

var caller = policy.Requester{Holder: "account:ci"}

func pulls() Request {
	return Request{Repositories: []string{"acme/widgets"}, Resolved: true, Host: "api.github.com", Method: "GET", Path: "/repos/acme/widgets/pulls"}
}

func selectionRows(policies ...policyrev.PolicyRow) policyrev.Rows {
	return policyrev.Rows{Credentials: []policyrev.CredentialRow{
		{Name: "github.a", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Accounts: []string{"acme"}, AppID: "101"}},
		{Name: "github.b", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Accounts: []string{"acme"}, AppID: "202"}},
	}, Policies: policies}
}

func snapshot(t *testing.T, rows policyrev.Rows) *cedarpolicy.Snapshot {
	t.Helper()
	s, err := cedarpolicy.NewSnapshot(412, rows)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func selectionSnapshot(t *testing.T, policies ...policyrev.PolicyRow) *cedarpolicy.Snapshot {
	t.Helper()
	return snapshot(t, selectionRows(policies...))
}

func permit(id, app, condition string) policyrev.PolicyRow {
	return policyrev.PolicyRow{ID: id, Effect: "permit", Text: fmt.Sprintf(`permit (principal, action == Action::"use", resource == Credential::%q) when { %s };`, app, condition)}
}

func refusal(t *testing.T, out Outcome, reason string, policies, apps []string) *Refusal {
	t.Helper()
	r := out.Refusal
	if out.Choice != nil || out.Fixed != nil || r == nil {
		t.Fatalf("want %s refusal; got choice=%+v refusal=%+v fixed=%+v", reason, out.Choice, r, out.Fixed)
	}
	if r.Reason != reason || r.Revision != 412 || !slices.Equal(r.Policies, policies) || !slices.Equal(r.Apps, apps) {
		t.Fatalf("refusal = %+v; want reason=%s revision=412 policies=%v apps=%v", r, reason, policies, apps)
	}
	return r
}

func choice(t *testing.T, out Outcome, app string, policies ...string) *Choice {
	t.Helper()
	c := out.Choice
	if out.Refusal != nil || out.Fixed != nil || c == nil || c.Credential != app || !slices.Equal(c.Policies, policies) {
		t.Fatalf("want %s from %v; got choice=%+v refusal=%+v fixed=%+v", app, policies, c, out.Refusal, out.Fixed)
	}
	return c
}

func TestRestrictedMemberGetsNoApp(t *testing.T) {
	principal := caller
	principal.Restricted = true
	req := pulls()
	req.Resolved = false
	out := Decide(selectionSnapshot(t, permit("allow", "github.a", `true`)), principal, nil, req)
	if out.Fixed == nil || out.Fixed.Code != "RESTRICTED_MEMBER" || out.Fixed.Reason != "restricted-member" || out.Refusal != nil || out.Choice != nil {
		t.Fatalf("want fixed restricted-member refusal before request checks, got %+v", out)
	}
	if len(out.RequestType) != 0 {
		t.Fatalf("fixed refusal matched a REST row: %v", out.RequestType)
	}
}

func TestSelectCandidateDecisions(t *testing.T) {
	a := permit("a", "github.a", `context.decision == "automatic"`)
	b := permit("b", "github.b", `context.decision == "automatic"`)
	person := permit("b-person", "github.b", `context.decision == "person"`)
	floor := policyrev.PolicyRow{ID: "floor", Effect: "forbid", Text: `forbid(principal, action == Action::"use", resource == Credential::"github.b") unless { context.decision == "person" };`}
	broken := policyrev.PolicyRow{ID: "broken", Effect: "forbid", Text: `forbid(principal, action == Action::"use", resource) when { 9223372036854775807 + (if context.decision == "automatic" then 1 else 0) > 0 };`}

	for _, tc := range []struct {
		name           string
		rules          []policyrev.PolicyRow
		reason         string
		policies, apps []string
	}{
		{name: "one-automatic-app", rules: []policyrev.PolicyRow{a}, policies: []string{"a"}},
		{name: "two-automatic-apps", rules: []policyrev.PolicyRow{b, a}, reason: "several", policies: []string{"a", "b"}, apps: []string{"github.a", "github.b"}},
		{name: "candidate-floor-beats-another-app", rules: []policyrev.PolicyRow{a, person, floor}, reason: "forbid", policies: []string{"floor"}},
		{name: "candidate-with-no-floor", rules: []policyrev.PolicyRow{a, person}, policies: []string{"a"}},
		{name: "error-beats-floor-and-several", rules: []policyrev.PolicyRow{a, b, floor, broken}, reason: "error", policies: []string{"broken"}},
		{name: "failed-forbid-without-a-permit-is-still-error", rules: []policyrev.PolicyRow{broken}, reason: "error", policies: []string{"broken"}},
		{name: "no-permit", reason: "none"},
		{name: "no-automatic-permit", rules: []policyrev.PolicyRow{person}, reason: "none", policies: []string{"b-person"}},
		{name: "two-permits-are-one-app", rules: []policyrev.PolicyRow{permit("a-two", "github.a", `true`), a}, policies: []string{"a", "a-two"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := Decide(selectionSnapshot(t, tc.rules...), caller, nil, pulls())
			wantType := []string{"pull_requests:read"}
			if !slices.Equal(out.RequestType, wantType) {
				t.Errorf("outcome request type = %v, want %v", out.RequestType, wantType)
			}
			if tc.reason != "" {
				r := refusal(t, out, tc.reason, tc.policies, tc.apps)
				if !slices.Equal(r.RequestType, wantType) {
					t.Errorf("refusal request type = %v, want %v", r.RequestType, wantType)
				}
				return
			}
			c := choice(t, out, "github.a", tc.policies...)
			if !slices.Equal(c.RequestType, wantType) {
				t.Errorf("choice request type = %v, want %v", c.RequestType, wantType)
			}
			if c.AppID != "101" || c.Account != "acme" || c.Scope.Value != "token" || !slices.Equal(c.Scope.Accounts, []string{"acme"}) || !slices.Equal(c.Scope.Repositories, []string{"acme/widgets"}) || !maps.Equal(c.Scope.Permissions, map[string]string{"pull_requests": "read", "metadata": "read"}) {
				t.Fatalf("scope or binding = %+v", c)
			}
		})
	}
}

func TestFloorOnNonCandidateRefusesNothing(t *testing.T) {
	s := selectionSnapshot(t, permit("a", "github.a", `true`), policyrev.PolicyRow{ID: "floor", Effect: "forbid", Text: `forbid(principal, action == Action::"use", resource == Credential::"github.b") unless { context.decision == "person" };`})
	choice(t, Decide(s, caller, nil, pulls()), "github.a", "a")
}

func TestSelectRequiresEachRepositoryAndTheActualRequestType(t *testing.T) {
	s := selectionSnapshot(t, permit("a", "github.a", `context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" && context.target has requestType && context.target.requestType == ["pull_requests:read"]`))
	choice(t, Decide(s, caller, nil, pulls()), "github.a", "a")
	req := pulls()
	req.Repositories = append(req.Repositories, "acme/gadgets")
	r := refusal(t, Decide(s, caller, nil, req), "none", nil, nil)
	if !slices.Equal(r.Repositories, []string{"acme/gadgets", "acme/widgets"}) || !slices.Equal(r.RequestType, []string{"pull_requests:read"}) {
		t.Fatalf("refusal context = %+v", r)
	}
	req = pulls()
	req.Method = "POST"
	r = refusal(t, Decide(s, caller, nil, req), "none", nil, nil)
	if !slices.Equal(r.RequestType, []string{"pull_requests:write"}) {
		t.Fatalf("request type = %v", r.RequestType)
	}
}

func TestSelectWithheldProfileWithholdsItsCredential(t *testing.T) {
	rows := selectionRows(
		permit("a", "github.a", `true`),
		permit("b", "github.b", `true`),
		policyrev.PolicyRow{ID: "withheld-floor", Effect: "forbid", Text: `forbid(principal, action == Action::"use", resource) when { context.withheld } unless { context.decision == "person" };`},
	)
	rows.Profiles = []policyrev.ProfileRow{{Name: "CI_READ", Credential: "github.b"}}
	s := snapshot(t, rows)
	principal := caller
	principal.Withheld = []string{"CI_READ"}
	refusal(t, Decide(s, principal, nil, pulls()), "forbid", []string{"withheld-floor"}, nil)
}

func TestSelectExcludesAnUnservedCredentialBeforeEvaluation(t *testing.T) {
	s := selectionSnapshot(t,
		permit("a", "github.a", `true`),
		permit("b", "github.b", `true`),
		policyrev.PolicyRow{ID: "floor", Effect: "forbid", Text: `forbid(principal, action == Action::"use", resource == Credential::"github.b") unless { context.decision == "person" };`},
	)
	refusal(t, Decide(s, caller, nil, pulls()), "forbid", []string{"floor"}, nil)
	d := Decider{Eligible: func(name string) bool { return name != "github.b" }}
	out := d.Decide(s, caller, nil, pulls())
	choice(t, out, "github.a", "a")
	if !slices.Equal(out.RequestType, []string{"pull_requests:read"}) {
		t.Fatalf("recorded request type = %v", out.RequestType)
	}
}

func TestSelectRequiresOneOwnerAndResolvedTargets(t *testing.T) {
	s := selectionSnapshot(t, permit("a", "github.a", `true`))
	for _, repos := range [][]string{{"acme/widgets"}, {"acme/widgets", "other/gadgets"}, {"acme/widgets/another"}} {
		req := pulls()
		req.Resolved = len(repos) > 1 || repos[0] != "acme/widgets"
		req.Repositories = repos
		out := Decide(s, caller, nil, req)
		r := refusal(t, out, "invalid-request", nil, nil)
		if !slices.Equal(out.RequestType, []string{"pull_requests:read"}) || !slices.Equal(r.RequestType, []string{"pull_requests:read"}) {
			t.Errorf("matched REST type missing for invalid repositories: outcome=%v refusal=%v", out.RequestType, r.RequestType)
		}
		if r.Remedy != "" {
			t.Fatalf("request names a repository; must not get the no-repository remedy: %+v", r)
		}
	}
}

func TestSelectRetainsMatchedRESTTypeWhenGraphQLContextIsInvalid(t *testing.T) {
	req := pulls()
	req.GraphQL = &GraphQLOperation{Operations: 1, Type: "query", RootFields: []string{"repository"}}
	out := Decide(selectionSnapshot(t, permit("a", "github.a", `true`)), caller, nil, req)
	r := refusal(t, out, "invalid-request", nil, nil)
	want := []string{"pull_requests:read"}
	if !slices.Equal(out.RequestType, want) || !slices.Equal(r.RequestType, want) {
		t.Fatalf("request type = %v in outcome and %v in refusal; want %v", out.RequestType, r.RequestType, want)
	}
}

func TestSelectSkipsAppThatDoesNotCoverTheAccount(t *testing.T) {
	rows := selectionRows(permit("a", "github.a", `true`), permit("b", "github.b", `true`))
	rows.Credentials[1].Attributes.Accounts = []string{"other"}
	choice(t, Decide(snapshot(t, rows), caller, nil, pulls()), "github.a", "a")
}

func TestNoRepositoryNeverInfersAnAccount(t *testing.T) {
	s := selectionSnapshot(t, permit("a", "github.a", `true`))
	for _, path := range []string{"/orgs/acme/actions/runners", "/user", "/search/issues"} {
		req := Request{Resolved: true, Host: "api.github.com", Method: "GET", Path: path}
		if r := refusal(t, Decide(s, caller, nil, req), "invalid-request", nil, nil); r.Remedy == "" {
			t.Errorf("%s: no remedy", path)
		}
	}
}

func TestSelectLowercasesRepositories(t *testing.T) {
	s := selectionSnapshot(t, permit("a", "github.a", `context.target has repository && context.target.repository == GitHubRepository::"acme/widgets"`))
	req := pulls()
	req.Repositories = []string{"Acme/Widgets", "acme/widgets"}
	c := choice(t, Decide(s, caller, nil, req), "github.a", "a")
	if !slices.Equal(c.Scope.Repositories, []string{"acme/widgets"}) || c.Account != "acme" || req.Repositories[0] != "Acme/Widgets" {
		t.Fatalf("scope = %+v, input repositories = %v", c.Scope, req.Repositories)
	}
}

func TestTwoCredentialsOneAppIDCountTwice(t *testing.T) {
	rows := selectionRows(permit("a", "github.a", `true`), permit("b", "github.b", `true`))
	rows.Credentials[1].Attributes.AppID = rows.Credentials[0].Attributes.AppID
	refusal(t, Decide(snapshot(t, rows), caller, nil, pulls()), "several", []string{"a", "b"}, []string{"github.a", "github.b"})
}

func TestGraphQLScopePerRepository(t *testing.T) {
	req := Request{Repositories: []string{"acme/widgets", "acme/gadgets"}, Resolved: true, Host: "api.github.com", Method: "POST", Path: "/graphql", GraphQL: &GraphQLOperation{Operations: 1, Type: "query", RootFields: []string{"repository"}}}
	forRepo := func(id, repo, permissions string) policyrev.PolicyRow {
		p := permit(id, "github.a", fmt.Sprintf(`context.target has repository && context.target.repository == GitHubRepository::%q && context.target has graphqlType && context.target.graphqlType == "query" && context.target has graphqlFields && context.target.graphqlFields == ["repository"]`, repo))
		if permissions != "" {
			p.Text = fmt.Sprintf("@githubPermissions(%q) %s", permissions, p.Text)
		}
		return p
	}
	a := forRepo("widgets", "acme/widgets", "checks:read,contents:write")
	b := forRepo("gadgets", "acme/gadgets", "contents:read,pull_requests:write")
	s := selectionSnapshot(t, a, b)
	out := Decide(s, caller, nil, req)
	c := choice(t, out, "github.a", "gadgets", "widgets")
	if len(out.RequestType) != 0 || len(c.RequestType) != 0 {
		t.Fatalf("GraphQL derived REST permissions: outcome=%v choice=%v", out.RequestType, c.RequestType)
	}
	if !maps.Equal(c.Scope.Permissions, map[string]string{"contents": "read", "metadata": "read"}) || !slices.Equal(c.Scope.Repositories, []string{"acme/gadgets", "acme/widgets"}) {
		t.Fatalf("scope = %+v", c.Scope)
	}
	b = forRepo("gadgets", "acme/gadgets", "")
	r := refusal(t, Decide(selectionSnapshot(t, a, b), caller, nil, req), "error", []string{"gadgets"}, nil)
	if len(r.RequestType) != 0 {
		t.Fatalf("GraphQL derived REST permissions: %+v", r)
	}
	req.GraphQL.Operations = 2
	refusal(t, Decide(s, caller, nil, req), "invalid-request", nil, nil)
}

func TestNonCanonicalPathIsInvalidRequest(t *testing.T) {
	s := selectionSnapshot(t, permit("a", "github.a", `true`))
	for _, path := range []string{"/repos/acme/widgets/pulls/", "/repos/acme/widgets/../widgets/pulls", "/repos/ac%2Fme/widgets/pulls", "/repos/acme/widgets/unsupported-endpoint"} {
		req := pulls()
		req.Path = path
		out := Decide(s, caller, nil, req)
		r := refusal(t, out, "invalid-request", nil, nil)
		if len(out.RequestType) != 0 || len(r.RequestType) != 0 {
			t.Errorf("%s: unmatched path has a REST request type: outcome=%v refusal=%v", path, out.RequestType, r.RequestType)
		}
	}
}

func TestEncodedRefsSelect(t *testing.T) {
	for _, tc := range []struct{ slashPath, decoded, permission string }{
		{"branches/feature%2Fx", "branches/feature/x", "contents"},
		{"git/ref/tags/v1%2F2", "git/ref/tags/v1/2", "contents"},
		{"compare/a...b%2Fc", "compare/a...b/c", "contents"},
		{"branches/feature%2Fx/protection", "branches/feature/x/protection", "administration"},
		{"contents/dir%2Ffile", "contents/dir/file", "contents"},
		{"contents/dir/file", "contents/dir/file", "contents"},
	} {
		t.Run(tc.slashPath, func(t *testing.T) {
			req := pulls()
			req.Path = "/repos/acme/widgets/" + tc.slashPath
			condition := fmt.Sprintf(`context.target has path && context.target.path == %q && context.target has requestType && context.target.requestType == [%q]`, "/repos/acme/widgets/"+tc.decoded, tc.permission+":read")
			c := choice(t, Decide(selectionSnapshot(t, permit("a", "github.a", condition)), caller, nil, req), "github.a", "a")
			if !maps.Equal(c.Scope.Permissions, map[string]string{tc.permission: "read", "metadata": "read"}) {
				t.Fatalf("permissions = %v", c.Scope.Permissions)
			}
		})
	}
}

func TestDecideAppOperationUsesTheAccountAndOperationNotInstallationOwners(t *testing.T) {
	p := policyrev.PolicyRow{ID: "op", Effect: "permit", Text: `permit(principal == Workload::"account:ci", action == Action::"app-operation", resource == Credential::"github.a") when { context.target has operation && context.target.operation == "rerun" && context.target has repository && context.target.repository == GitHubRepository::"other/widgets" };`}
	s := selectionSnapshot(t, p)
	c := choice(t, DecideAppOperation(s, caller, nil, "rerun", "Other/Widgets"), "github.a", "op")
	if c.AppID != "101" || c.Account != "other" || len(c.Scope.Accounts) != 0 {
		t.Fatalf("want App binding with no token scope, got %+v", c)
	}
	refusal(t, DecideAppOperation(s, caller, nil, "cancel", "other/widgets"), "none", nil, nil)
	refusal(t, DecideAppOperation(s, policy.Requester{Holder: "account:other"}, nil, "rerun", "other/widgets"), "none", nil, nil)
	refusal(t, DecideAppOperation(s, caller, nil, "rerun", ""), "invalid-request", nil, nil)
}
