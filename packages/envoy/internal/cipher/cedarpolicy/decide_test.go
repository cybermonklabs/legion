package cedarpolicy

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/cedar-policy/cedar-go/types"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func appRows(policies ...policyrev.PolicyRow) policyrev.Rows {
	return policyrev.Rows{
		Credentials: []policyrev.CredentialRow{
			{Name: "github.a", StoreID: "secret/a", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Owner: "shared", Tier: "human", AppID: "123", Accounts: []string{"acme"}}},
			{Name: "github.b", StoreID: "secret/b", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Owner: "bob@example.com", Tier: "human", AppID: "456"}},
		},
		Profiles: []policyrev.ProfileRow{{Name: "github.a.read", Credential: "github.a"}}, Policies: policies,
	}
}

func permit(id, text string) policyrev.PolicyRow {
	return policyrev.PolicyRow{ID: id, Effect: "permit", Text: text}
}
func forbid(id, text string) policyrev.PolicyRow {
	return policyrev.PolicyRow{ID: id, Effect: "forbid", Text: text}
}

func compiledFor(t *testing.T, rows policyrev.Rows) *Compiled {
	t.Helper()
	c, err := Compile(12, rows)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func checkAnswer(t *testing.T, c *Compiled, r Request, kind string, ids ...string) {
	t.Helper()
	a := c.Authorize(r)
	if a.Err != nil || len(a.Errors) != 0 || a.Kind != kind || !slices.Equal(a.Policies, ids) {
		t.Fatalf("Authorize(%+v) = %+v; want %q %v", r, a, kind, ids)
	}
}

func TestIndexedResourceViewsMatchUnfilteredAuthorization(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("app-a", `permit(principal, action == Action::"use", resource == Credential::"github.a");`),
		permit("app-b", `permit(principal, action == Action::"use", resource == Credential::"github.b");`),
		permit("app-operation", `permit(principal, action == Action::"app-operation", resource == Profile::"github.a.read");`),
		permit("profile-parent", `permit(principal, action == Action::"use", resource in Credential::"github.a");`),
		forbid("unscoped-floor", `forbid(principal == Person::"bob@example.com", action, resource) unless { context.decision == "person" };`),
	))
	unfiltered := *c
	unfiltered.resourceViews = nil
	key := resourceKey{uid("Action", "use"), uid("Profile", "github.a.read")}
	if got := c.resourceViews[key]; len(got) == 0 || len(got) == len(c.policies) {
		t.Fatalf("indexed credential did not prune only irrelevant policies: %d of %d", len(got), len(c.policies))
	}
	for _, r := range []Request{
		{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Holder: "workload-a"}},
		{Action: policy.ActionUse, Name: "github.b", Requester: policy.Requester{Holder: "workload-b"}},
		{Action: policy.ActionUse, Name: "github.a.read", Requester: policy.Requester{Person: true, Operator: "bob@example.com"}},
		{Action: policy.ActionAppOperation, Name: "github.a.read", Requester: policy.Requester{Holder: "workload-a"}},
	} {
		got, want := c.Authorize(r), unfiltered.Authorize(r)
		if want.Err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%+v: indexed %+v, unfiltered %+v", r, got, want)
		}
	}
}

func TestPrincipalClassesKeepDistinctIdentitiesAndDecisions(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("named", `permit(principal == Person::"bob@example.com", action == Action::"use", resource == Credential::"github.a");`),
		permit("workload", `permit(principal, action == Action::"use", resource == Credential::"github.a") when { principal in [Workload::"named"] };`),
		permit("group", `permit(principal in Group::"g@example.com", action == Action::"use", resource == Credential::"github.a");`),
	))
	principals := []policy.Requester{
		{Operator: "unused1@example.com", Person: true}, {Operator: "unused2@example.com", Person: true},
		{Operator: "bob@example.com", Person: true}, {Operator: "member@example.com", Person: true},
		{Holder: "named"}, {Holder: "unnamed"},
	}
	groups := principalTestGroups{}
	reps, classes := c.PrincipalClasses(principals, groups)
	if len(reps) != 5 || !slices.Equal(classes, []int{0, 0, 1, 2, 3, 4}) {
		t.Fatalf("policy classes = %v, want only unnamed people combined", classes)
	}
	for i, principal := range principals {
		req := Request{Action: policy.ActionUse, ResourceType: "Credential", Name: "github.a", Groups: groups, Requester: principal}
		want := c.Authorize(req)
		req.Requester = reps[classes[i]]
		got := c.Authorize(req)
		if want.Err != nil || !reflect.DeepEqual(got, want) || (want.Kind == policy.Automatic) != (i >= 2 && i <= 4) {
			t.Fatalf("%+v: representative %+v, individual %+v", principal, got, want)
		}
	}

	dynamic := compiledFor(t, appRows(permit("spelling", `permit(principal is Workload, action == Action::"use", resource == Credential::"github.a") when { principal.spelling == "named" };`)))
	reps, classes = dynamic.PrincipalClasses([]policy.Requester{{Holder: "named"}, {Holder: "unnamed"}}, nil)
	if len(reps) != 2 || classes != nil {
		t.Fatalf("holder spelling can change the outcome, got %v and %v", reps, classes)
	}
}

type principalTestGroups struct{}

func (principalTestGroups) Membership(group, login string) (bool, bool) {
	return group == "g@example.com" && login == "member@example.com", true
}

func TestPrincipalClassesKeepProjectFacts(t *testing.T) {
	c := compiledFor(t, appRows(permit("project", `permit(principal, action == Action::"use", resource == Credential::"github.a") when { principal.projects.contains("EXAMPLE") || principal.listsPrivate };`)))
	ps := []policy.Requester{
		{Holder: "same-a", Named: []string{"PUBLIC"}, ProjectStates: map[string]policy.ProjectState{"PUBLIC": policy.ProjectPublic}},
		{Holder: "same-b", Named: []string{"GONE"}, ProjectStates: map[string]policy.ProjectState{"GONE": policy.ProjectMissing}},
		{Holder: "named", Projects: []string{"EXAMPLE"}},
		{Holder: "private", Named: []string{"OTHER"}, ProjectStates: map[string]policy.ProjectState{"OTHER": policy.ProjectPrivate}},
	}
	reps, classes := c.PrincipalClasses(ps, nil)
	if len(reps) != 3 || !slices.Equal(classes, []int{0, 0, 1, 2}) {
		t.Fatalf("project facts must keep distinct principals separate: %v", classes)
	}
	for i, p := range ps {
		req := Request{Action: policy.ActionUse, ResourceType: "Credential", Name: "github.a", Requester: p}
		want := c.Authorize(req)
		req.Requester = reps[classes[i]]
		got := c.Authorize(req)
		if want.Err != nil || !reflect.DeepEqual(got, want) || (want.Kind == policy.Automatic) != (i >= 2) {
			t.Fatalf("%+v: representative %+v, individual %+v", p, got, want)
		}
	}
}

func TestPrincipalClassesKeepCredentialProjectStates(t *testing.T) {
	rows := appRows(permit("public", `permit(principal, action == Action::"use", resource is Credential) when { resource.projectState == "public" };`))
	rows.Credentials[0].Attributes.Project = "ALPHA"
	rows.Credentials[1].Attributes.Project = "BETA"
	c := compiledFor(t, rows)
	ps := []policy.Requester{
		{ProjectStates: map[string]policy.ProjectState{"BETA": policy.ProjectPublic}},
		{ProjectStates: map[string]policy.ProjectState{"ALPHA": policy.ProjectStateUnknown, "BETA": policy.ProjectPublic}},
		{ProjectStates: map[string]policy.ProjectState{"ALPHA": policy.ProjectMissing, "BETA": policy.ProjectPublic}},
		{ProjectStates: map[string]policy.ProjectState{"ALPHA": policy.ProjectPrivate, "BETA": policy.ProjectPublic}},
		{ProjectStates: map[string]policy.ProjectState{"ALPHA": policy.ProjectPublic, "BETA": policy.ProjectPrivate}},
		{ProjectStates: map[string]policy.ProjectState{"ALPHA": policy.ProjectPublic, "BETA": policy.ProjectPublic}},
	}
	for i := range ps {
		ps[i].Holder = "workload"
	}
	reps, classes := c.PrincipalClasses(ps, nil)
	if len(reps) != 5 || !slices.Equal(classes, []int{0, 0, 1, 2, 3, 4}) {
		t.Fatalf("classes = %v; want only unresolved and explicit unknown grouped", classes)
	}
	for i, p := range ps {
		for _, row := range rows.Credentials {
			req := Request{Action: policy.ActionUse, ResourceType: "Credential", Name: row.Name, Requester: p}
			want := c.Authorize(req)
			req.Requester = reps[classes[i]]
			got := c.Authorize(req)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("input %d, %s: representative %+v, individual %+v", i, row.Name, got, want)
			}
			if row.Name == "github.a" && i < 2 && !errors.Is(got.Err, policy.ErrNoProjectState) {
				t.Errorf("input %d, %s: got %+v, want an unknown project state error", i, row.Name, got)
			}
		}
	}
}

func TestCedarTargetAndPrincipalDecisions(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("pulls", `permit(principal,action == Action::"use", resource == Credential::"github.a") when { context.decision == "automatic" && context.target has repository && context.target.repository in GitHubAccount::"acme" && context.target has requestType && ["pull_requests:read"].containsAll(context.target.requestType) };`),
		permit("google", `permit(principal,action == Action::"use", resource == Credential::"github.a") when { context.decision == "automatic" && context.target has googleScope && context.target.googleScope == "test.read" };`),
		permit("proxy", `permit(principal,action == Action::"use", resource == Credential::"github.a") when { context.decision == "automatic" && context.target has host && context.target.host == "api.example.com" && context.target has method && context.target.method == "GET" && context.target has path && context.target.path like "/allowed/*" };`),
		permit("person-login", `permit(principal == Person::"bob@example.com", action == Action::"use", resource == Credential::"github.b") when { context.decision == "person" };`),
	))
	workload := policy.Requester{Holder: "account:worker", Operator: "bob@example.com"}
	for _, tc := range []struct {
		name     string
		target   Target
		kind, id string
	}{
		{"repository and permission", Target{Repository: "acme/widgets", RequestType: []string{"pull_requests:read"}}, "automatic", "pulls"},
		{"other repository", Target{Repository: "other/widgets", RequestType: []string{"pull_requests:read"}}, "", ""},
		{"other permission", Target{Repository: "acme/widgets", RequestType: []string{"pull_requests:write"}}, "", ""},
		{"google scope", Target{GoogleScope: "test.read"}, "automatic", "google"},
		{"other google scope", Target{GoogleScope: "test.write"}, "", ""},
		{"proxy", Target{Host: "api.example.com", Method: "GET", Path: "/allowed/item"}, "automatic", "proxy"},
		{"other host", Target{Host: "other.example.com", Method: "GET", Path: "/allowed/item"}, "", ""},
		{"other method", Target{Host: "api.example.com", Method: "POST", Path: "/allowed/item"}, "", ""},
		{"other path", Target{Host: "api.example.com", Method: "GET", Path: "/denied/item"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ids []string
			if tc.id != "" {
				ids = []string{tc.id}
			}
			checkAnswer(t, c, Request{Action: policy.ActionUse, Name: "github.a", Requester: workload, Target: tc.target}, tc.kind, ids...)
		})
	}
	r := Request{Action: policy.ActionUse, Name: "github.b", Requester: workload}
	checkAnswer(t, c, r, "")
	r.Requester.Person = true
	checkAnswer(t, c, r, "person", "person-login")
}

func TestCedarFloorsJudgeAndApproval(t *testing.T) {
	rows := appRows(
		permit("auto", `permit(principal, action == Action::"use", resource in Credential::"github.a") when { context.decision == "automatic" };`),
		forbid("person-floor", `forbid(principal, action == Action::"use", resource == Profile::"github.a.read") unless { context.decision == "person" };`),
		permit("person", `permit(principal, action == Action::"use", resource in Credential::"github.a") when { context.decision == "person" };`),
		permit("judge", `@judgeSeconds("60") permit(principal, action == Action::"use", resource in Credential::"github.b") when { context.decision == "judge" && context.lifetime <= duration("60s") };`),
		permit("judge-fallback", `permit(principal, action == Action::"use", resource == Credential::"github.b") when { context.decision == "person" };`),
		permit("shared-approval", `permit(principal, action == Action::"approve", resource == Credential::"github.a") when { context.decision == "automatic" };`),
	)
	c := compiledFor(t, rows)
	bob := policy.Requester{Person: true, Operator: "bob@example.com"}
	checkAnswer(t, c, Request{Action: policy.ActionUse, Name: "github.a.read", Requester: bob}, "person", "person")
	checkAnswer(t, c, Request{Action: "approve", Name: "github.a", Requester: bob}, "automatic", "shared-approval")
	r := Request{Action: policy.ActionUse, Name: "github.b", Requester: bob, Lifetime: policy.Lifetime{Seconds: 60}}
	checkAnswer(t, c, r, "person", "judge-fallback")
	r.JudgeAsked = true
	checkAnswer(t, c, r, "judge", "judge")
	r.Lifetime.Seconds++
	checkAnswer(t, c, r, "person", "judge-fallback")
	rows.Policies = rows.Policies[:4]
	r.JudgeAsked = false
	checkAnswer(t, compiledFor(t, rows), r, "")
}

func TestCedarAuthorityAndAppField(t *testing.T) {
	const actions = `[Action::"introspect", Action::"login", Action::"enrol", Action::"register", Action::"operate", Action::"connect"]`
	c := compiledFor(t, appRows(
		permit("authority", `permit(principal == Workload::"account:operator", action in `+actions+`, resource == Broker::"cipher");`),
		permit("admin", `permit(principal == Person::"bob@example.com", action == Action::"administer", resource in Credential::"github.a");`),
		permit("app-op", `permit(principal == Workload::"account:operator", action == Action::"app-operation", resource == Credential::"github.a") when {context.target has operation && context.target.operation == "installations"};`),
		permit("field", `permit(principal == Person::"bob@example.com", action == Action::"app-field", resource == Credential::"github.b");`),
	))
	operator := policy.Requester{Holder: "account:operator"}
	bob := policy.Requester{Person: true, Operator: "bob@example.com"}
	for _, a := range []policy.Action{"introspect", "login", "enrol", "register", "operate", "connect", "app-operation", "administer"} {
		t.Run(string(a), func(t *testing.T) {
			r := Request{Action: a, ResourceType: "Broker", Name: "cipher", Requester: operator}
			id := "authority"
			switch a {
			case "app-operation":
				r.ResourceType, r.Name, r.Target.Operation = "Credential", "github.a", "installations"
				id = "app-op"
			case "administer":
				r.ResourceType, r.Name, r.Requester = "Credential", "github.a", bob
				id = "admin"
			}
			checkAnswer(t, c, r, "automatic", id)
			r.Requester = policy.Requester{Holder: "account:other"}
			if a == "administer" {
				if a := c.Authorize(r); a.Err == nil || a.Kind != "" {
					t.Fatalf("administer as workload: %+v", a)
				}
				r.Requester = policy.Requester{Person: true, Operator: "other@example.com"}
			}
			checkAnswer(t, c, r, "")
		})
	}
	administer := Request{Action: "administer", ResourceType: "Profile", Name: "github.a.read", Requester: bob}
	checkAnswer(t, c, administer, "automatic", "admin")
	administer.Requester = policy.Requester{Person: true, Operator: "other@example.com"}
	checkAnswer(t, c, administer, "")
	r := Request{Action: policy.ActionAppField, Name: "github.b", Requester: bob}
	checkAnswer(t, c, r, "automatic", "field")
	r.Requester.Operator = "other@example.com"
	checkAnswer(t, c, r, "")
	r.Requester = bob
	r.Name = "github.a"
	checkAnswer(t, c, r, "")
}

func TestNoPolicyRefusesEverything(t *testing.T) {
	c := compiledFor(t, appRows())
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Person: true, Operator: "bob@example.com"}, JudgeAsked: true}
	checkAnswer(t, c, r, "")
}

func TestProfileProjectState(t *testing.T) {
	rows := appRows(permit("project", `permit(principal, action == Action::"use", resource is Profile) when { resource.projectState == "private" && principal.projects.contains(resource.project) };`))
	rows.Credentials[0].Attributes.Project = "INFRA"
	c := compiledFor(t, rows)
	r := Request{Action: policy.ActionUse, Name: "github.a.read", Requester: policy.Requester{Holder: "account:worker", Projects: []string{"INFRA"}, ProjectStates: map[string]policy.ProjectState{"INFRA": policy.ProjectPrivate}}}
	checkAnswer(t, c, r, "automatic", "project")
	r.Requester.Projects = nil
	checkAnswer(t, c, r, "")
	r.Requester.ProjectStates = nil
	if a := c.Authorize(r); a.Err == nil || a.Kind != "" {
		t.Fatalf("missing project state: %+v", a)
	}
}

type staleDirectory struct{}

func (staleDirectory) Membership(group, login string) (bool, bool) {
	return group == "g@example.com" && login == "bob@example.com", false
}

func TestStaleGroupTwoEvaluations(t *testing.T) {
	p := permit("group", `permit(principal in Group::"g@example.com",action == Action::"use",resource) when {context.decision == "automatic"};`)
	// A group nobody can read is unread, whether its reader failed or there is none.
	for _, groups := range []record.Groups{staleDirectory{}, nil} {
		r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Person: true, Operator: "bob@example.com"}, Groups: groups}
		c := compiledFor(t, appRows(p))
		a := c.Authorize(r)
		if a.Kind != "" || !slices.Equal(a.StaleGroups, []string{"group:g@example.com"}) || Label(a, LabelFacts{}) != policy.ReasonRequesterGroupUnread {
			t.Fatalf("stale-only permission from %T: %+v", groups, a)
		}
		c = compiledFor(t, appRows(p, permit("person", `permit(principal,action == Action::"use",resource) when {context.decision == "person"};`)))
		checkAnswer(t, c, r, "person", "person")
	}
}

func TestLabelOrder(t *testing.T) {
	r := policy.Requester{Restricted: true, Named: []string{"OTHER"}, ProjectStates: map[string]policy.ProjectState{"OTHER": policy.ProjectPrivate, "P": policy.ProjectMissing}}
	f := LabelFacts{Requester: r, Attributes: policyrev.CredentialAttributes{Project: "P", ProjectChannels: "alerts"}}
	a := Answer{StaleWouldAllow: true}
	if got := Label(a, f); got != policy.ReasonRestrictedMember {
		t.Fatal(got)
	}
	f.Requester.Restricted = false
	if got := Label(a, f); got != policy.ReasonRequesterGroupUnread {
		t.Fatal(got)
	}
	a.StaleWouldAllow = false
	if got := Label(a, f); got != policy.ReasonProjectMissing {
		t.Fatal(got)
	}
	r.ProjectStates["P"] = policy.ProjectPrivate
	if got := Label(a, f); got != policy.ReasonProjectNotNamed {
		t.Fatal(got)
	}
	f.Requester.Projects = []string{"P"}
	if got := Label(a, f); got != policy.ReasonProjectChannelsNeedAirlock {
		t.Fatal(got)
	}
	f.Attributes.Proxied = true
	if got := Label(a, f); got != policy.ReasonNoPolicyPermits {
		t.Fatal(got)
	}
	// Who may ask is told before the project is: Open is the answer were the project no matter.
	f.Requester.Projects = nil
	for _, tc := range []struct {
		open Answer
		want string
	}{
		{Answer{Kind: "person"}, policy.ReasonProjectNotNamed},
		{Answer{StaleWouldAllow: true}, policy.ReasonRequesterGroupUnread},
		{Answer{Kind: "person", StaleWouldAllow: true}, policy.ReasonProjectNotNamed},
		{Answer{}, policy.ReasonNoPolicyPermits},
	} {
		f.Open = &tc.open
		if got := Label(a, f); got != tc.want {
			t.Errorf("Label with the project open answering %+v = %q, want %q", tc.open, got, tc.want)
		}
	}
}

// TestAProfilesOwnTierIsNotItsApps asks one policy of an App, of a profile that sets its own tier
// and of a sibling that takes the App's. The App's entity keeps its own tier in every request.
func TestAProfilesOwnTierIsNotItsApps(t *testing.T) {
	for _, tc := range []struct{ app, own string }{{policy.TierAgent, policy.TierHuman}, {policy.TierHuman, policy.TierAgent}} {
		rows := appRows(permit("agent-tier", `permit(principal, action == Action::"use", resource) when { resource.tier == "agent" && context.decision == "automatic" };`))
		rows.Credentials[0].Attributes.Tier = tc.app
		rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: "github.a.review", Credential: "github.a", Tier: tc.own})
		c := compiledFor(t, rows)
		for name, tier := range map[string]string{"github.a": tc.app, "github.a.read": tc.app, "github.a.review": tc.own} {
			r := Request{Action: policy.ActionUse, Name: name, Requester: policy.Requester{Holder: "workload"}}
			if tier == policy.TierAgent {
				checkAnswer(t, c, r, policy.Automatic, "agent-tier")
			} else {
				checkAnswer(t, c, r, "")
			}
			e, err := c.entities(r)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := e.entities[uid("Credential", "github.a")].Attributes.Get("tier"); got != types.String(tc.app) {
				t.Errorf("asking for %s gave the App the tier %v, want %s", name, got, tc.app)
			}
		}
	}
}

func TestSnapshotSharedApproval(t *testing.T) {
	s, err := NewSnapshot(12, appRows(permit("approval", `permit(principal,action == Action::"use",resource == Profile::"github.a.read") when {context.decision == "person"};`)))
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Decide(policy.ActionUse, "github.a.read", policy.Requester{Person: true, Operator: "bob@example.com"}, policy.Lifetime{}, policy.Target{}, false, nil)
	if err != nil || d.Outcome != policy.Approval || d.Approver != record.AnyoneApprover || !slices.Equal(d.Policies, []string{"approval"}) {
		t.Fatalf("decision=%+v err=%v", d, err)
	}
	if err := record.CheckDecider(record.KindAgentSecret, d.Approver, "", "other@example.com", nil); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionControls(t *testing.T) {
	const profile = "github.a.read"
	allowed := permit("allow-alice", `permit (principal == Person::"alice@example.com", action == Action::"use", resource in Credential::"github.a");`)
	floor := forbid("person-floor", `forbid (principal, action == Action::"use", resource == Profile::"github.a.read") unless { context.decision == "person" };`)
	req := Request{Action: policy.ActionUse, Name: profile, Requester: policy.Requester{Person: true, Operator: "alice@example.com"}}
	withPermit := compiledFor(t, appRows(allowed))
	noPermit := compiledFor(t, appRows())
	withFloor := compiledFor(t, appRows(allowed, floor))
	type scenario struct {
		engine *Compiled
		kind   string
	}
	scenarios := []scenario{{withPermit, "automatic"}, {noPermit, ""}, {withFloor, "person"}}
	assertion := func(answer Answer, kind string) bool {
		return answer.Err == nil && len(answer.Errors) == 0 && answer.Kind == kind
	}
	for _, tc := range scenarios {
		if got := tc.engine.Authorize(req); !assertion(got, tc.kind) {
			t.Fatalf("decision = %+v, want kind %q", got, tc.kind)
		}
	}
	for _, control := range []struct {
		name  string
		index int
		run   func(*Compiled) Answer
	}{
		{"refuse-all", 0, func(*Compiled) Answer { return noPermit.Authorize(req) }},
		{"allow-unmatched", 1, func(engine *Compiled) Answer {
			a := engine.Authorize(req)
			if a.Kind == "" && a.Err == nil && len(a.Errors)+len(a.Forbids) == 0 {
				a.Kind = policy.Automatic
			}
			return a
		}},
		{"ignore-floor", 2, func(*Compiled) Answer { return withPermit.Authorize(req) }},
	} {
		t.Run(control.name, func(t *testing.T) {
			tc := scenarios[control.index]
			if got := control.run(tc.engine); assertion(got, tc.kind) {
				t.Fatalf("control escaped the decision check: %+v", got)
			}
		})
	}
}
