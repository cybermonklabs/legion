package cedarpolicy

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func TestPermitsOnlyRetainsForbidDiagnostics(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("candidate", `permit(principal, action == Action::"use", resource);`),
		forbid("auto-floor", `forbid(principal, action == Action::"use", resource) unless { context.decision == "judge" || context.decision == "person" };`),
		forbid("judge-floor", `forbid(principal, action == Action::"use", resource) when { context.decision == "judge" };`),
	))
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Holder: "account:example"}, JudgeAsked: true}
	full := c.Authorize(r)
	if full.Kind != "person" || !slices.Equal(full.Forbids, []string{"auto-floor", "judge-floor"}) {
		t.Fatalf("full evaluation: %+v", full)
	}
	permits := c.PermitsOnly().Authorize(r)
	if permits.Kind != "automatic" || !slices.Equal(permits.Policies, []string{"candidate"}) || !slices.Equal(permits.Forbids, []string{"auto-floor"}) {
		t.Fatalf("candidate evaluation: %+v", permits)
	}
	r.Decision = "judge"
	permits = c.PermitsOnly().Authorize(r)
	if permits.Kind != "judge" || !slices.Equal(permits.Forbids, []string{"judge-floor"}) {
		t.Fatalf("exact judge evaluation: %+v", permits)
	}
	r.Decision = "automatic"
	full = c.Authorize(r)
	if full.Kind != "" || !slices.Equal(full.Forbids, []string{"auto-floor"}) {
		t.Fatalf("exact automatic evaluation: %+v", full)
	}
}

func TestSnapshotEnumeratesOnlyMatchingGitHubAppCredentials(t *testing.T) {
	rows := appRows()
	rows.Credentials[1].Attributes.Kind = "other"
	rows.Credentials = append(rows.Credentials,
		policyrev.CredentialRow{Name: "github.other", Attributes: policyrev.CredentialAttributes{Kind: "github-app", Accounts: []string{"other"}, AppID: "33"}},
		policyrev.CredentialRow{Name: "github.installations", Attributes: policyrev.CredentialAttributes{Kind: "github-installations", Accounts: []string{"acme"}, AppID: "99"}},
	)
	s, err := NewSnapshot(12, rows)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for name, id := range s.GitHubCredentials("acme") {
		found = append(found, name+":"+id)
	}
	if !slices.Equal(found, []string{"github.a:123"}) {
		t.Fatalf("acme's App credentials = %v", found)
	}
	found = nil
	for name, _ := range s.GitHubCredentials("") {
		found = append(found, name)
	}
	if !slices.Equal(found, []string{"github.a", "github.other"}) {
		t.Fatalf("all App credentials = %v", found)
	}
}

func TestApplicablePolicyErrorNeverPermits(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("would-allow", `permit(principal, action == Action::"use", resource);`),
		forbid("fault", `forbid(principal, action == Action::"use", resource) when { context.lifetime < duration("1s") && (9223372036854775807 + 1) == 0 };`),
	))
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Holder: "account:example"}}
	for _, engine := range []*Compiled{c, c.PermitsOnly()} {
		a := engine.Authorize(r)
		if a.Kind != "" || !slices.Equal(a.Errors, []string{"fault"}) {
			t.Fatalf("invalid evaluation: %+v", a)
		}
		r.Lifetime.Seconds = 1
		checkAnswer(t, engine, r, "automatic", "would-allow")
		r.Lifetime.Seconds = 0
	}
}

func TestPrincipalPartsDropsTargetButNotPrincipal(t *testing.T) {
	c := compiledFor(t, appRows(permit("narrowed", `permit(principal,action == Action::"use",resource == Credential::"github.a") when { principal == Person::"bob@example.com" && context.decision == "automatic" && context.target has repository && context.target.repository in GitHubAccount::"acme" };`)))
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Person: true, Operator: "bob@example.com"}}
	checkAnswer(t, c, r, "")
	checkAnswer(t, c.PrincipalParts(), r, "automatic", "narrowed")
	r.Requester.Operator = "other@example.com"
	checkAnswer(t, c.PrincipalParts(), r, "")
}

func TestSnapshotOwnsRowsAndBounds(t *testing.T) {
	rows := appRows(
		permit("specific-cap", `@maxGrant("60s") permit(principal, action == Action::"use", resource == Profile::"github.a.read") when {context.decision == "automatic" && (!context.session && context.lifetime <= duration("60s"))};`),
		permit("inherited-judge", `@judgeSeconds("90") @maxGrant("60s") permit(principal, action == Action::"use", resource in Credential::"github.a") when { context.decision == "judge" && context.lifetime <= duration("90s") && (!context.session && context.lifetime <= duration("60s")) };`),
	)
	s, err := NewSnapshot(12, rows)
	if err != nil {
		t.Fatal(err)
	}
	rows.Credentials[0].Attributes.Accounts[0] = "mutated"
	s.Rows().Credentials[0].Name = "mutated"
	s.Rows().Profiles[0].Credential = "mutated"
	if s.Rows().Credentials[0].Attributes.Accounts[0] != "acme" || s.Rows().Credentials[0].Name != "github.a" || s.Rows().Profiles[0].Credential != "github.a" {
		t.Fatal("snapshot handed out its own mutable rows")
	}
	if got := s.MaxGrant("github.a.read"); got != time.Minute {
		t.Fatalf("MaxGrant=%v", got)
	}
	if n, ok := s.JudgeSeconds("github.a.read"); !ok || n != 90 {
		t.Fatalf("JudgeSeconds=%d,%v", n, ok)
	}
	if n, ok := s.JudgeSeconds("github.b"); ok || n != 0 {
		t.Fatalf("unrelated JudgeSeconds=%d,%v", n, ok)
	}
	r := Request{Action: policy.ActionUse, Name: "github.a.read", Requester: policy.Requester{Holder: "account:example"}, Decision: "judge", Lifetime: policy.Lifetime{Seconds: 60}}
	checkAnswer(t, s.Compiled(), r, "judge", "inherited-judge")
	r.Lifetime.Seconds++
	checkAnswer(t, s.Compiled(), r, "")
	r.Lifetime = policy.Lifetime{Session: true}
	checkAnswer(t, s.Compiled(), r, "")
	before := s.Digest()
	reordered := s.Rows()
	slices.Reverse(reordered.Credentials)
	slices.Reverse(reordered.Policies)
	s2, err := NewSnapshot(13, reordered)
	if err != nil || before == "" || s2.Digest() != before {
		t.Fatalf("digest changed under row reorder: %v, %v", s2, err)
	}
	reordered.Credentials[0].Attributes.AppID = "457"
	s3, err := NewSnapshot(13, reordered)
	if err != nil || s3.Digest() == before {
		t.Fatalf("digest did not change with changed App: %v, %v", s3, err)
	}
}

func TestGitHubPermissionsOfDecidingPolicy(t *testing.T) {
	c := compiledFor(t, appRows(permit("graphql", `@githubPermissions("contents:read,pull_requests:write") permit(principal,action == Action::"use",resource) when { context.target has graphqlType && context.target.graphqlType == "query" };`)))
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Holder: "account:example"}, Target: Target{GraphQLType: "query"}}
	checkAnswer(t, c, r, "automatic", "graphql")
	a := c.Authorize(r)
	if p, ok := c.GitHubPermissions(a.Policies[0]); !ok || p != "contents:read,pull_requests:write" {
		t.Fatalf("permissions = %q,%v", p, ok)
	}
	if p, ok := c.GitHubPermissions("other"); ok || p != "" {
		t.Fatalf("permissions for unknown policy = %q,%v", p, ok)
	}
}

func TestSnapshotDistinguishesJudgeFromPerson(t *testing.T) {
	s, err := NewSnapshot(12, appRows(
		permit("judge", `@judgeSeconds("60") permit(principal == Person::"bob@example.com", action == Action::"use", resource) when { context.decision == "judge" && context.lifetime <= duration("60s") };`),
		permit("person", `permit(principal, action == Action::"use", resource == Credential::"github.a") when { context.decision == "person" };`),
	))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ login, name, kind, outcome string }{
		{"bob@example.com", "github.a", "judge", policy.Approval},
		{"other@example.com", "github.a", "person", policy.Approval},
		{"other@example.com", "github.b", "", policy.Deny},
	} {
		d, err := s.Decide(policy.ActionUse, tc.name, policy.Requester{Person: true, Operator: tc.login}, policy.Lifetime{Seconds: 30}, policy.Target{}, true, nil)
		if err != nil || d.Kind != tc.kind || d.Outcome != tc.outcome {
			t.Errorf("%s asking for %s: %+v, %v; want %q and %q", tc.login, tc.name, d, err, tc.kind, tc.outcome)
		}
	}
}

func TestUncappedAlternativeDoesNotPreRefuseLifetime(t *testing.T) {
	s, err := NewSnapshot(12, appRows(
		permit("capped", `@maxGrant("60s") permit(principal == Person::"bob@example.com", action == Action::"use", resource == Credential::"github.a") when { !context.session && context.lifetime <= duration("60s") };`),
		permit("uncapped", `permit(principal == Person::"other@example.com", action == Action::"use", resource == Credential::"github.a");`),
	))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.MaxGrant("github.a"); got != 0 {
		t.Errorf("MaxGrant = %v, want no pre-refusal", got)
	}
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Person: true, Operator: "bob@example.com"}, Lifetime: policy.Lifetime{Seconds: 61}}
	checkAnswer(t, s.Compiled(), r, "")
	r.Requester.Operator = "other@example.com"
	checkAnswer(t, s.Compiled(), r, "automatic", "uncapped")
}
