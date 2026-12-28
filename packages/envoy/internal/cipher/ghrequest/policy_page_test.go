package ghrequest

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy/cedarpolicytest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func widgetsSnapshot(t *testing.T, texts ...string) *cedarpolicy.Snapshot {
	t.Helper()
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{Name: "WIDGETS_APP", Attributes: policyrev.CredentialAttributes{Kind: policy.TypeGitHubApp, Accounts: []string{"acme"}}}},
		Profiles:    []policyrev.ProfileRow{{Name: "WIDGETS_READ", Credential: "WIDGETS_APP"}},
	}
	for i, text := range texts {
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "team/" + string(rune('a'+i)), Effect: strings.Fields(text)[0], Text: text})
	}
	snapshot, err := cedarpolicy.NewSnapshot(42, rows)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// TestRequestPoliciesOfThePage decides each kind of request the page names, and the grant that
// carries them, by each of its examples about a request. The bare forms are the page's own examples
// with their test for a GitHub request taken out: they answer every request alike and refuse the
// grant, which is why the page says to keep that test.
func TestRequestPoliciesOfThePage(t *testing.T) {
	// A permit with no condition on the request, as each one the conversion writes is.
	const anyRequest = `permit (principal, action == Action::"use", resource == Profile::"WIDGETS_READ") when { context.decision == "automatic" };`
	const requestsAlone, orTheGrant = "context.target has method &&\n  ", "!(context.target has method) ||\n    "
	graphQL := apiRequest("POST", "/graphql", "acme/widgets")
	graphQL.GraphQL = &GraphQLOperation{Readable: true, Type: "mutation", RootFields: []string{"createPullRequest"}}
	const write, read, mutation = "a pull request write", "a pull request read", "a GraphQL mutation"
	requests := []struct {
		name string
		Request
	}{
		{write, apiRequest("POST", "/repos/acme/widgets/pulls", "acme/widgets")},
		{read, apiRequest("GET", "/repos/acme/widgets/pulls", "acme/widgets")},
		{"HEAD", apiRequest("HEAD", "/repos/acme/widgets/pulls", "acme/widgets")},
		{"a trailing slash", apiRequest("GET", "/repos/acme/widgets/pulls/", "acme/widgets")},
		{"a repository by its id", apiRequest("GET", "/repositories/101/pulls", "acme/widgets")},
		{"GET /", apiRequest("GET", "/")},
		{mutation, graphQL},
		{"git over HTTPS", Request{Host: "github.com", Method: "GET", Path: "/acme/widgets.git/info/refs", Repositories: []string{"acme/widgets"}}},
	}
	var all, allButRead []string
	for _, r := range requests {
		all = append(all, r.name)
		if r.name != read {
			allButRead = append(allButRead, r.name)
		}
	}

	typed, strict := cedarpolicytest.Policy(t, "no-pull-request-writes"), cedarpolicytest.Policy(t, "no-pull-request-writes-or-untyped")
	permit, project := cedarpolicytest.Policy(t, "only-pull-request-reads"), cedarpolicytest.Policy(t, "only-one-project")
	field := cedarpolicytest.Condition(t, "`(context\\.target has graphqlFields && [^`]+)`")
	for _, row := range []struct {
		name     string
		policies []string
		project  string
		refused  []string
		reason   string
		grant    bool
	}{
		{"no policy of the page", []string{anyRequest}, "", nil, "", true},
		{"a forbid on a type", []string{anyRequest, typed}, "", []string{write}, "forbid", true},
		{"a forbid on a type or none", []string{anyRequest, strict}, "", allButRead, "forbid", true},
		{"that forbid, bare", []string{anyRequest, cedarpolicytest.Without(t, strict, requestsAlone)}, "", allButRead, "forbid", false},
		{"a permit of a type", []string{permit}, "", allButRead, "none", true},
		{"that permit, bare", []string{cedarpolicytest.Without(t, permit, orTheGrant)}, "", allButRead, "none", false},
		{"that permit beside one of any request", []string{anyRequest, permit}, "", nil, "", true},
		{"a forbid on a GraphQL field", []string{anyRequest, `forbid (principal, action == Action::"use", resource in Credential::"WIDGETS_APP") when { ` + field + ` };`}, "", []string{mutation}, "forbid", true},
		{"a forbid on other projects, for its own", []string{anyRequest, project}, "WIDGETS", nil, "", true},
		{"a forbid on other projects, for another", []string{anyRequest, project}, "GADGETS", all, "forbid", true},
		{"a forbid on other projects, for none", []string{anyRequest, project}, "", all, "forbid", true},
		{"that forbid, bare, for its own", []string{anyRequest, cedarpolicytest.Without(t, project, requestsAlone)}, "WIDGETS", nil, "", false},
	} {
		snapshot := widgetsSnapshot(t, row.policies...)
		grant := Grant{Name: "WIDGETS_READ", Kind: policy.Automatic, Lifetime: policy.Lifetime{Seconds: 900}, Project: row.project}
		var refused []string
		for _, r := range requests {
			out := Decide(snapshot, person, nil, grant, r.Request)
			if out.Allowed {
				continue
			}
			refused = append(refused, r.name)
			if out.Refusal.Reason != row.reason {
				t.Errorf("%s: %s is refused %q; want %q", row.name, r.name, out.Refusal.Reason, row.reason)
			}
		}
		if !slices.Equal(refused, row.refused) {
			t.Errorf("%s refuses %q; want %q of %q", row.name, refused, row.refused, all)
		}
		// The decision on the grant is the one a request for the profile gets, and a live grant's
		// re-check: it names no GitHub request, and no project.
		decided, err := snapshot.Decide(policy.ActionUse, grant.Name, person, grant.Lifetime, policy.Target{}, false, nil)
		if err != nil {
			t.Fatalf("%s: decide the grant: %v", row.name, err)
		}
		if given := decided.Outcome == policy.Automatic; given != row.grant {
			t.Errorf("%s: the grant is given: %t (%s); want %t", row.name, given, decided.Reason, row.grant)
		}
	}
}

// TestATypeReadAfterOrNeedsItsOwnGuard: validation refuses the page's strict forbid without its
// second test of requestType, though the first is on the other side of the same ||. The control is
// the forbid as the page shows it.
func TestATypeReadAfterOrNeedsItsOwnGuard(t *testing.T) {
	strict := cedarpolicytest.Policy(t, "no-pull-request-writes-or-untyped")
	if _, err := cedarpolicy.ParsePolicy("team/strict", strict); err != nil {
		t.Fatalf("the page's own policy is refused: %v", err)
	}
	if _, err := cedarpolicy.ParsePolicy("team/unguarded", cedarpolicytest.Without(t, strict, "context.target has requestType &&\n      ")); err == nil || !strings.Contains(err.Error(), "requestType") {
		t.Errorf("the policy without its second test is answered %v; want a refusal that names requestType", err)
	}
}
