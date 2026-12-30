package ghrequest

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const allowP = `permit (principal, action == Action::"use", resource == Profile::"P");`
const allowP2 = `permit (principal, action == Action::"use", resource == Profile::"P2");`
const allowQ = `permit (principal, action == Action::"use", resource == Profile::"Q");`

var person = policy.Requester{Operator: "ada@example.com", Person: true}
var automatic = Grant{Name: "P", Kind: "automatic", Lifetime: policy.Lifetime{Seconds: 60}}

func requestSnapshot(t *testing.T, texts ...string) *cedarpolicy.Snapshot {
	t.Helper()
	row := func(name string) policyrev.CredentialRow {
		return policyrev.CredentialRow{Name: name, Attributes: policyrev.CredentialAttributes{Kind: "github-app", Accounts: []string{"acme"}}}
	}
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{row("A"), row("B")},
		Profiles:    []policyrev.ProfileRow{{Name: "P", Credential: "A"}, {Name: "P2", Credential: "A"}, {Name: "Q", Credential: "B"}},
	}
	for i, text := range texts {
		effect := "permit" // which an annotation can stand before
		if strings.HasPrefix(text, "forbid") {
			effect = "forbid"
		}
		rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: string(rune('a' + i)), Effect: effect, Text: text})
	}
	snapshot, err := cedarpolicy.NewSnapshot(42, rows)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func apiRequest(method, path string, repos ...string) Request {
	return Request{APIHost: true, Host: "api.github.com", Method: method, Path: path, Repositories: repos}
}

func requireAllowed(t *testing.T, out Outcome, ids ...string) {
	t.Helper()
	if !out.Allowed || out.Refusal != nil || out.Revision != 42 || !slices.Equal(out.Policies, ids) {
		t.Fatalf("expected allow from revision 42 with %v, got %+v (%+v)", ids, out, out.Refusal)
	}
}

func requireRefusal(t *testing.T, out Outcome, reason string, ids ...string) {
	t.Helper()
	if out.Allowed || out.Refusal == nil || out.Revision != 42 || out.Refusal.Revision != 42 || out.Refusal.Reason != reason || !slices.Equal(out.Refusal.Policies, ids) || len(out.Policies) != 0 {
		t.Fatalf("expected refusal %s with %v, got %+v (%+v)", reason, ids, out, out.Refusal)
	}
}

func TestDecideAsksOnlyTheGrantProfile(t *testing.T) {
	req := apiRequest("GET", "/repos/acme/widgets", "acme/widgets")
	var visited []string
	d := Decider{AfterAnswer: func(repo string) { visited = append(visited, repo) }}
	requireAllowed(t, d.Decide(requestSnapshot(t, allowP, allowP2, allowQ), person, nil, automatic, req), "a")
	for _, profile := range []string{"P", "P2", "Q"} {
		visited = nil
		grant := automatic
		grant.Name = profile
		out := d.Decide(requestSnapshot(t, allowP2, allowQ), person, nil, grant, req)
		switch profile {
		case "P":
			requireRefusal(t, out, "none")
		case "P2":
			requireAllowed(t, out, "a")
		case "Q":
			requireAllowed(t, out, "b")
		}
		if !slices.Equal(visited, []string{"acme/widgets"}) {
			t.Fatalf("profile %s checked %v", profile, visited)
		}
	}
}

func TestDecideAtGrantKind(t *testing.T) {
	s := requestSnapshot(t, `permit (principal, action == Action::"use", resource == Profile::"P") when { context.decision == "person" };`,
		`forbid (principal, action == Action::"use", resource == Profile::"P") unless { context.decision == "person" || context.decision == "automatic" };`)
	req := apiRequest("GET", "/rate_limit")
	grant := automatic
	grant.Kind = "person"
	requireAllowed(t, Decide(s, person, nil, grant, req), "a")
	requireRefusal(t, Decide(s, person, nil, automatic, req), "none")
	s = requestSnapshot(t, `permit (principal, action == Action::"use", resource == Profile::"P") when { context.decision == "person" };`,
		`forbid (principal, action == Action::"use", resource == Profile::"P") unless { context.decision == "person" };`)
	requireAllowed(t, Decide(s, person, nil, grant, req), "a")
	requireRefusal(t, Decide(s, person, nil, automatic, req), "forbid", "b")
}

// TestAHeldGrantIsAllowedAtOnceOrByItsOwnKind: a request on a grant that a person or the judge decided is
// allowed for each repository that the policy gives at once or permits that decision for. What forbids
// the kind that did not decide neither refuses the request nor is named. Where neither kind is allowed,
// the refusal names what forbids the grant's own. A policy that cannot be evaluated for either kind refuses
// the request, and a permit for a group that was not read allows nothing.
func TestAHeldGrantIsAllowedAtOnceOrByItsOwnKind(t *testing.T) {
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	use := func(effect, condition string) string {
		return effect + ` (principal, action == Action::"use", resource == Profile::"P") when { ` + condition + ` };`
	}
	of := func(repository string) string {
		return `context.target has repository && context.target.repository == GitHubRepository::"` + repository + `"`
	}
	const atOnce, byPerson = `context.decision == "automatic"`, `context.decision == "person"`
	byJudge := `@judgeSeconds("900") ` + use("permit", `context.decision == "judge" && context.lifetime <= duration("900s")`)
	toAGroup := strings.Replace(use("permit", byPerson), "(principal,", `(principal in Group::"approvers@example.com",`, 1)
	req := apiRequest("POST", "/graphql", widgets, gadgets)
	req.GraphQL = &GraphQLOperation{Readable: true, Type: "query", RootFields: []string{"repository"}}
	for _, row := range []struct {
		name     string
		kind     string   // the grant's
		policies []string // with the ids a, b and so on
		reason   string   // of the refusal, and "" where the request is allowed
		ids      []string
	}{
		{"a person's, given at once since", "person", []string{use("permit", atOnce)}, "", []string{"a"}},
		{"the judge's, given at once since", "judge", []string{use("permit", atOnce)}, "", []string{"a"}},
		{"a person's, by its own permit", "person", []string{use("permit", byPerson)}, "", []string{"a"}},
		{"a person's, one repository each way", "person",
			[]string{use("permit", atOnce+" && "+of(widgets)), use("permit", byPerson+" && "+of(gadgets))}, "", []string{"a", "b"}},
		{"a person's, with a forbid on what is given at once", "person",
			[]string{use("permit", byPerson), use("forbid", atOnce)}, "", []string{"a"}},
		{"a person's given at once, with a forbid on a person's", "person",
			[]string{use("permit", atOnce), use("forbid", byPerson)}, "", []string{"a"}},
		{"the judge's, by its own permit", "judge", []string{byJudge}, "", []string{"a"}},
		{"a person's, on a withheld name", "person",
			[]string{use("permit", byPerson), use("forbid", `context.withheld && context.decision != "person"`)}, "", []string{"a"}},

		{"a person's, by a permit for a group that was not read", "person", []string{toAGroup}, "none", nil},
		{"a person's, with a policy that fails for what is given at once", "person",
			[]string{use("permit", byPerson), use("permit", atOnce+" && 9223372036854775807 + 1 > 0")}, "error", []string{"b"}},
		{"the judge's, on a withheld name", "judge",
			[]string{byJudge, use("forbid", `context.withheld && context.decision != "person"`)}, "forbid", []string{"b"}},
		{"a person's, with a forbid on both", "person",
			[]string{use("permit", atOnce), use("permit", byPerson), use("forbid", atOnce+" || "+byPerson)}, "forbid", []string{"c"}},
		{"a person's, with a forbid at one repository", "person", []string{use("permit", atOnce), use("forbid", of(gadgets))}, "forbid", []string{"b"}},
		{"a person's, with no permit and a forbid on what is given at once", "person", []string{use("forbid", atOnce)}, "none", nil},
		{"the judge's, by a person's permit", "judge", []string{use("permit", byPerson)}, "none", nil},
		{"one given at once, by a person's permit", "automatic", []string{use("permit", byPerson)}, "none", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			snapshot, grant, session := requestSnapshot(t, row.policies...), automatic, person
			grant.Kind = row.kind
			if strings.Contains(row.name, "withheld") {
				session.Withheld = []string{"P"}
			}
			out := Decide(snapshot, session, nil, grant, req) // with no reader, no group is read
			if row.reason == "" {
				requireAllowed(t, out, row.ids...)
			} else {
				requireRefusal(t, out, row.reason, row.ids...)
			}
		})
	}
}

func TestDecidePassesGrantProjectAndIssue(t *testing.T) {
	s := requestSnapshot(t, `permit (principal, action == Action::"use", resource == Profile::"P") when { context has project && context.project == "alpha" && context has issue && context.issue == "ALPHA-1" };`)
	req := apiRequest("GET", "/rate_limit")
	grant := automatic
	grant.Project, grant.Issue = "alpha", "ALPHA-1"
	requireAllowed(t, Decide(s, person, nil, grant, req), "a")
	grant.Project = "beta"
	requireRefusal(t, Decide(s, person, nil, grant, req), "none")
	grant.Project, grant.Issue = "alpha", ""
	requireRefusal(t, Decide(s, person, nil, grant, req), "none")
}

func TestDecideNoPermitIsNone(t *testing.T) {
	requireRefusal(t, Decide(requestSnapshot(t), person, nil, automatic, apiRequest("GET", "/rate_limit")), "none")
}

func TestDecideEachRepository(t *testing.T) {
	s := requestSnapshot(t, allowP, `forbid (principal, action == Action::"use", resource == Profile::"P") when { context.target has repository && context.target.repository == GitHubRepository::"acme/gadgets" };`)
	req := apiRequest("POST", "/graphql", "acme/widgets", "acme/gadgets")
	req.GraphQL = &GraphQLOperation{Readable: true, Type: "query", RootFields: []string{"repository"}}
	requireRefusal(t, Decide(s, person, nil, automatic, req), "forbid", "b")
	req.Repositories = []string{"acme/widgets"}
	requireAllowed(t, Decide(s, person, nil, automatic, req), "a")
}

func TestDecideErrorRefusesFirst(t *testing.T) {
	const overflow = `forbid (principal, action == Action::"use", resource == Profile::"P") when { context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" && 9223372036854775807 + 1 > 0 };`
	req := apiRequest("POST", "/graphql", "acme/gadgets", "acme/widgets")
	req.GraphQL = &GraphQLOperation{Readable: true, Type: "query", RootFields: []string{"repository"}}
	s := requestSnapshot(t, overflow)
	requireRefusal(t, Decide(s, person, nil, automatic, req), "error", "a")
	req.Repositories = req.Repositories[:1]
	requireRefusal(t, Decide(s, person, nil, automatic, req), "none")
	req.Repositories = []string{"acme/widgets"}
	requireRefusal(t, Decide(requestSnapshot(t, overflow, allowP, `forbid (principal, action == Action::"use", resource == Profile::"P");`), person, nil, automatic, req), "error", "a")
}

// TestDecideSaysWhyCedarFailedOutsideTheRefusal: a decision Cedar could not be asked for says why
// in Outcome.Err, and the refusal its caller reads says "error" and none of those words. The
// controls are a policy that failed to evaluate, which the refusal names and Err does not, and a
// decision that was made.
func TestDecideSaysWhyCedarFailedOutsideTheRefusal(t *testing.T) {
	const overflow = `forbid (principal, action == Action::"use", resource == Profile::"P2") when { 9223372036854775807 + 1 > 0 };`
	s := requestSnapshot(t, allowP, overflow)
	account := policy.Requester{Holder: "google:caller@example.com"}
	gone, kindless := automatic, automatic
	gone.Name, kindless.Kind = "GONE", ""
	for _, row := range []struct {
		name string
		out  Outcome
		is   error
		says string
	}{
		{"a profile no row holds", Decide(s, person, nil, gone, apiRequest("GET", "/rate_limit")), policy.ErrUnknownSecret, policy.ErrUnknownSecret.Error()},
		{"an App operation on such a profile", DecideAppOperation(s, account, nil, "GONE", "getApp", ""), policy.ErrUnknownSecret, policy.ErrUnknownSecret.Error()},
		{"a repository after one that was decided", Decide(s, person, nil, automatic, apiRequest("GET", "/rate_limit", "acme/widgets", "widgets")), nil, "invalid GitHub repository"},
		{"a grant of no kind", Decide(s, person, nil, kindless, apiRequest("GET", "/rate_limit")), nil, "no decision kind"},
	} {
		requireRefusal(t, row.out, "error")
		if row.out.Err == nil || !strings.Contains(row.out.Err.Error(), row.says) || row.is != nil && !errors.Is(row.out.Err, row.is) {
			t.Errorf("%s: Err = %v; want it to say %q", row.name, row.out.Err, row.says)
		}
		body, err := json.Marshal(row.out.Refusal)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), row.says) {
			t.Errorf("%s: the caller reads %s, which says why Cedar failed", row.name, body)
		}
	}
	unevaluated := automatic
	unevaluated.Name = "P2"
	failed := Decide(s, person, nil, unevaluated, apiRequest("GET", "/rate_limit"))
	requireRefusal(t, failed, "error", "b")
	allowed := Decide(s, person, nil, automatic, apiRequest("GET", "/rate_limit"))
	requireAllowed(t, allowed, "a")
	if failed.Err != nil || allowed.Err != nil {
		t.Errorf("Err = %v for a policy that failed to evaluate and %v for an allowed request; want none for either", failed.Err, allowed.Err)
	}
}

func TestDecideRequestTypeForbid(t *testing.T) {
	s := requestSnapshot(t, allowP, `forbid (principal, action == Action::"use", resource == Profile::"P") when { context.target has requestType && context.target.requestType.contains("pull_requests:write") };`)
	req := apiRequest("PATCH", "/repos/acme/widgets/pulls/1", "acme/widgets")
	requireRefusal(t, Decide(s, person, nil, automatic, req), "forbid", "b")
	req.Method = "GET"
	requireAllowed(t, Decide(s, person, nil, automatic, req), "a")
}

func TestDecideRootFieldForbid(t *testing.T) {
	s := requestSnapshot(t, allowP, `forbid (principal, action == Action::"use", resource == Profile::"P") when { context.target has graphqlFields && context.target.graphqlFields.contains("createIssue") };`)
	req := apiRequest("POST", "/graphql", "acme/widgets")
	req.GraphQL = &GraphQLOperation{Readable: true, Type: "mutation", RootFields: []string{"createIssue"}}
	requireRefusal(t, Decide(s, person, nil, automatic, req), "forbid", "b")
}

func TestDecideReadsWithheld(t *testing.T) {
	s := requestSnapshot(t, allowP, `forbid (principal, action == Action::"use", resource == Profile::"P") when { context.withheld } unless { context.decision == "person" };`)
	p := person
	p.Withheld = []string{"P"}
	requireRefusal(t, Decide(s, p, nil, automatic, apiRequest("GET", "/rate_limit")), "forbid", "b")
}

func TestDecideNoRepository(t *testing.T) {
	req := apiRequest("GET", "/orgs/acme/actions/runners")
	var visited []string
	d := Decider{AfterAnswer: func(repo string) { visited = append(visited, repo) }}
	const needsRepo = `forbid (principal, action == Action::"use", resource == Profile::"P") when { context.target has repository && context.target.repository in GitHubAccount::"acme" };`
	requireAllowed(t, d.Decide(requestSnapshot(t, allowP, needsRepo), person, nil, automatic, req), "a")
	if !slices.Equal(visited, []string{""}) {
		t.Fatal(visited)
	}
	const ownerOnly = `forbid (principal, action == Action::"use", resource == Profile::"P") when { !(context.target has repository) && context.target has path && context.target.path like "/orgs/*" };`
	requireRefusal(t, Decide(requestSnapshot(t, allowP, ownerOnly), person, nil, automatic, req), "forbid", "b")
	req.Repositories = []string{"acme/inferred"}
	requireRefusal(t, Decide(requestSnapshot(t, allowP, needsRepo), person, nil, automatic, req), "forbid", "b")
	requireAllowed(t, Decide(requestSnapshot(t, allowP, ownerOnly), person, nil, automatic, req), "a")
}

func TestDecideLowercasesRepositories(t *testing.T) {
	s := requestSnapshot(t, allowP, `permit (principal, action == Action::"use", resource == Profile::"P") when { context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" };`)
	var visited []string
	d := Decider{AfterAnswer: func(repo string) { visited = append(visited, repo) }}
	requireAllowed(t, d.Decide(s, person, nil, automatic, apiRequest("GET", "/repos/ACME/Widgets", "ACME/Widgets", "other/gadgets", "acme/widgets")), "a", "b")
	if !slices.Equal(visited, []string{"acme/widgets", "other/gadgets"}) {
		t.Fatal(visited)
	}
}

func TestPercentEncodedSegmentMatches(t *testing.T) {
	s := requestSnapshot(t, `permit (principal, action == Action::"use", resource == Profile::"P") when { context.target has path && context.target.path == "/repos/acme/widgets/pulls" && context.target has requestType && context.target.requestType.contains("pull_requests:read") };`)
	out := Decide(s, person, nil, automatic, apiRequest("GET", "/repos/acme/widgets/%70ulls"))
	requireAllowed(t, out, "a")
	if !slices.Equal(out.RequestType, []string{"pull_requests:read"}) {
		t.Fatal(out.RequestType)
	}
}

func TestNonCanonicalPathIsInvalidRequest(t *testing.T) {
	s := requestSnapshot(t, allowP)
	for _, path := range []string{"/repos/acme/widgets/contents/a%5Cb", "/repos/acme/widgets/contents/a%252Fb"} {
		req := apiRequest("GET", path, "acme/widgets")
		out := Decide(s, person, nil, automatic, req)
		requireRefusal(t, out, "invalid-request")
		if len(out.Refusal.Repositories)+len(out.Refusal.RequestType) != 0 {
			t.Fatal(out.Refusal)
		}
		req.APIHost, req.Host = false, "github.com"
		out = Decide(s, person, nil, automatic, req)
		requireAllowed(t, out, "a")
		if len(out.RequestType) != 0 {
			t.Fatal(out.RequestType)
		}
	}
}

func TestTrailingSlashCarriesNoRequestType(t *testing.T) {
	out := Decide(requestSnapshot(t, allowP), person, nil, automatic, apiRequest("GET", "/repos/acme/widgets/pulls/"))
	requireAllowed(t, out, "a")
	if len(out.RequestType) != 0 {
		t.Fatal(out.RequestType)
	}
}

func TestGraphQLUnreadableIsInvalidRequest(t *testing.T) {
	s := requestSnapshot(t, `permit (principal, action == Action::"use", resource == Profile::"P") when { !(context.target has graphqlType) };`)
	for _, g := range []*GraphQLOperation{nil, {Type: "query"}, {Readable: true, Type: "subscription"}} {
		req := apiRequest("POST", "/graphql")
		req.GraphQL = g
		requireRefusal(t, Decide(s, person, nil, automatic, req), "invalid-request")
		req.APIHost, req.Host = false, "github.com"
		requireAllowed(t, Decide(s, person, nil, automatic, req), "a")
	}
}

func TestUnlistedPathDecidedWithoutRequestType(t *testing.T) {
	req := apiRequest("GET", "/rate_limit")
	out := Decide(requestSnapshot(t, allowP), person, nil, automatic, req)
	requireAllowed(t, out, "a")
	if len(out.RequestType) != 0 {
		t.Fatal(out.RequestType)
	}
	requireRefusal(t, Decide(requestSnapshot(t, `permit (principal, action == Action::"use", resource == Profile::"P") when { context.target has requestType };`), person, nil, automatic, req), "none")
}

func TestEncodedRefsCarryRequestType(t *testing.T) {
	s := requestSnapshot(t, allowP)
	for _, tc := range []struct{ path, permission string }{
		{"branches/feature%2Fx", "contents:read"}, {"git/ref/tags/v1%2F2", "contents:read"},
		{"compare/a...b%2Fc", "contents:read"}, {"branches/feature%2Fx/protection", "administration:read"},
		{"contents/dir%2Ffile", "contents:read"}, {"contents/dir/file", "contents:read"},
	} {
		out := Decide(s, person, nil, automatic, apiRequest("GET", "/repos/acme/widgets/"+tc.path))
		requireAllowed(t, out, "a")
		if !slices.Contains(out.RequestType, tc.permission) {
			t.Errorf("%s: type %v lacks %s", tc.path, out.RequestType, tc.permission)
		}
	}
}

func TestDecideAppOperationOnBindingProfile(t *testing.T) {
	const appPermit = `permit (principal == Workload::"google:caller@example.com", action == Action::"app-operation", resource == Profile::"P") when { context.lifetime == duration("0s") && (if context.target has repository then context.target.repository == GitHubRepository::"acme/widgets" else true) };`
	s := requestSnapshot(t, appPermit, `forbid (principal, action == Action::"app-operation", resource == Profile::"P") when { context.target has operation && context.target.operation == "blocked" };`)
	account := policy.Requester{Holder: "google:caller@example.com", Operator: "unrelated@example.com", Person: true}
	requireAllowed(t, DecideAppOperation(s, account, nil, "P", "getRepositoryInstallation", "ACME/Widgets"), "a")
	requireAllowed(t, DecideAppOperation(s, account, nil, "P", "getApp", ""), "a")
	requireRefusal(t, DecideAppOperation(s, account, nil, "P", "getRepositoryInstallation", "acme/other"), "none")
	requireRefusal(t, DecideAppOperation(s, account, nil, "P", "", "acme/widgets"), "invalid-request")
	requireRefusal(t, DecideAppOperation(s, account, nil, "P", "blocked", ""), "forbid", "b")
}
