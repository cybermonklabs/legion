package cedarpolicy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestSnapshotDigestsAPrivateKind: a row read back with a null kind is the row that was written with
// none, and a changed limit is another revision.
func TestSnapshotDigestsAPrivateKind(t *testing.T) {
	digest := func(private string) string {
		rows := appRows()
		rows.Profiles[0].PrivateKind = json.RawMessage(private)
		s, err := NewSnapshot(12, rows)
		if err != nil {
			t.Fatal(err)
		}
		return s.Digest()
	}
	if digest("") != digest("null") {
		t.Error("a null private kind has another digest than none")
	}
	if none, all, nothing := digest(""), digest(`{"allow":null}`), digest(`{"allow":[]}`); none == all || all == nothing {
		t.Errorf("digests %s, %s, %s; want three", none, all, nothing)
	}
}

// TestAProxiedProfileIsNotSentToAProxy: project-channels asks for a proxy, and the profile's own is
// one, so another denial of such a profile is not explained by that tag.
func TestAProxiedProfileIsNotSentToAProxy(t *testing.T) {
	r := policy.Requester{
		Holder: "workload", Withheld: []string{"github.a.read"}, Projects: []string{"PRIVATE"}, Named: []string{"PRIVATE"},
		ProjectStates: map[string]policy.ProjectState{"PRIVATE": policy.ProjectPrivate},
	}
	for kind, want := range map[string]string{"": policy.ReasonProjectChannelsNeedAirlock, "airlock": policy.ReasonNoPolicyPermits} {
		rows := appRows(permit("not-withheld", `permit(principal, action == Action::"use", resource) when { context.decision == "automatic" && !context.withheld };`))
		rows.Credentials[0].Attributes.ProjectChannels = policy.ProjectChannelsSlack
		rows.Profiles[0].ProxyKind = kind
		s, err := NewSnapshot(12, rows)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Decide(policy.ActionUse, "github.a.read", r, policy.Lifetime{Seconds: 1}, policy.Target{}, false, nil)
		if err != nil || d.Outcome != policy.Deny || d.Reason != want {
			t.Errorf("behind the kind %q: %+v, %v; want a denial for %s", kind, d, err, want)
		}
	}
}

// TestOnlyAServicesScopeIsOpenedToExplain: a scope that a person writes may say who may ask, so a
// requester outside it is unlisted, and is not told that the App belongs to a closed project.
func TestOnlyAServicesScopeIsOpenedToExplain(t *testing.T) {
	bob := policy.Requester{Person: true, Operator: "bob@example.com", ProjectStates: map[string]policy.ProjectState{"PRIVATE": policy.ProjectPrivate}}
	for scope, want := range map[string]string{
		`Person::"ada@example.com"`:  policy.ReasonNoPolicyPermits,
		`Service::"example-service"`: policy.ReasonProjectNotNamed,
	} {
		rows := appRows(permit("scoped", `permit(principal in `+scope+`, action == Action::"use", resource) when { context.decision == "automatic" && resource.projectState == "public" };`))
		rows.Credentials[0].Attributes.Project = "PRIVATE"
		s, err := NewSnapshot(12, rows)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Decide(policy.ActionUse, "github.a.read", bob, policy.Lifetime{Seconds: 1}, policy.Target{}, false, nil)
		if err != nil || d.Reason != want {
			t.Errorf("a person's own scope was opened, or a service's was not: in %s: %+v, %v; want a denial for %s", scope, d, err, want)
		}
	}
}

func TestSnapshotWithholdsEveryNameOfTheCredential(t *testing.T) {
	rows := appRows()
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: "CI_WRITE", Credential: "github.a"})
	s, err := NewSnapshot(12, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, withheld := range []string{"github.a", "github.a.read", "CI_WRITE"} {
		requester := policy.Requester{Withheld: []string{withheld}}
		for _, name := range []string{"github.a", "github.a.read", "CI_WRITE"} {
			if !s.Withholds(requester, name) {
				t.Errorf("withholding %s did not cover %s", withheld, name)
			}
		}
		if s.Withholds(requester, "github.b") {
			t.Errorf("withholding %s covered an unrelated credential", withheld)
		}
	}
}

// TestDecideWithholdsASupersededCredentialsOwnProfiles: github.a is superseded, so its name is now a
// profile of github.b. Its own profile is withheld with itself, and not with github.b's names. The
// github_app field asks for the credential github.a itself, whatever its name is a profile of.
func TestDecideWithholdsASupersededCredentialsOwnProfiles(t *testing.T) {
	const notWithheld = `", resource) when { context.decision == "automatic" && !context.withheld };`
	rows := appRows(permit("use", `permit(principal, action == Action::"use`+notWithheld), permit("field", `permit(principal, action == Action::"app-field`+notWithheld))
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: "github.a", Credential: "github.b"})
	s, err := NewSnapshot(12, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action               policy.Action
		withheld, name, want string
	}{
		{policy.ActionUse, "github.a.read", "github.a.read", policy.Deny},
		{policy.ActionUse, "github.a.read", "github.a", policy.Automatic},
		{policy.ActionUse, "github.a", "github.a.read", policy.Automatic},
		{policy.ActionUse, "github.a", "github.a", policy.Deny},
		{policy.ActionUse, "github.b", "github.a.read", policy.Automatic},
		{policy.ActionUse, "github.b", "github.a", policy.Deny},
		{policy.ActionAppField, "github.a.read", "github.a", policy.Deny},
		{policy.ActionAppField, "github.b", "github.a", policy.Automatic},
	} {
		r := policy.Requester{Holder: "workload", Withheld: []string{tc.withheld}}
		d, err := s.Decide(tc.action, tc.name, r, policy.Lifetime{Seconds: 1}, policy.Target{}, false, nil)
		if err != nil || d.Outcome != tc.want {
			t.Errorf("withholding %s, %s of %s is %+v, %v; want %s", tc.withheld, tc.action, tc.name, d, err, tc.want)
		}
		if got := s.Withholds(r, tc.name); tc.action == policy.ActionUse && got != (tc.want == policy.Deny) {
			t.Errorf("Withholds(%s, %s) = %v, which is not what Decide answers", tc.withheld, tc.name, got)
		}
	}
}

func TestApplicablePolicyErrorNeverPermits(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("would-allow", `permit(principal, action == Action::"use", resource);`),
		forbid("fault", `forbid(principal, action == Action::"use", resource) when { context.lifetime < duration("1s") && (9223372036854775807 + 1) == 0 };`),
	))
	r := Request{Action: policy.ActionUse, Name: "github.a", Requester: policy.Requester{Holder: "account:example"}}
	a := c.Authorize(r)
	if a.Kind != "" || !slices.Equal(a.Errors, []string{"fault"}) {
		t.Fatalf("invalid evaluation: %+v", a)
	}
	// The ID and Cedar's text are apart: a decision that failed is recorded with the ID alone.
	if len(a.ErrorTexts) != 1 || !strings.HasPrefix(a.ErrorTexts[0], "fault: ") || a.ErrorTexts[0] == "fault: " {
		t.Fatalf("the failed policy's text is %q; want its ID and what Cedar said of it", a.ErrorTexts)
	}
	r.Lifetime.Seconds = 1
	checkAnswer(t, c, r, "automatic", "would-allow")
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

// TestTheJudgesSecondsCapAGrantWithNoOtherCap: a permit for the judge that has no @maxGrant covers a grant of its
// @judgeSeconds and no longer one, so the longest grant of the name counts them.
func TestTheJudgesSecondsCapAGrantWithNoOtherCap(t *testing.T) {
	judge := permit("judge", `@judgeSeconds("900") permit(principal, action == Action::"use", resource in Credential::"github.a") when { context.decision == "judge" && context.lifetime <= duration("900s") };`)
	person := func(limit string) policyrev.PolicyRow {
		return permit("person", `@maxGrant("`+limit+`") permit(principal, action == Action::"use", resource in Credential::"github.a") when { context.decision == "person" && (!context.session && context.lifetime <= duration("`+limit+`")) };`)
	}
	for _, tc := range []struct {
		what    string
		permits []policyrev.PolicyRow
		want    time.Duration
	}{
		{"the judge's permit is the only one", []policyrev.PolicyRow{judge}, 15 * time.Minute},
		{"a person's permit has a lower cap", []policyrev.PolicyRow{judge, person("600s")}, 15 * time.Minute},
		{"a person's permit has a higher cap", []policyrev.PolicyRow{judge, person("1200s")}, 20 * time.Minute},
		{"a person's permit has no cap", []policyrev.PolicyRow{judge, permit("person", `permit(principal, action == Action::"use", resource in Credential::"github.a") when { context.decision == "person" };`)}, 0},
	} {
		s, err := NewSnapshot(12, appRows(tc.permits...))
		if err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		for _, name := range []string{"github.a", "github.a.read"} {
			if got := s.MaxGrant(name); got != tc.want {
				t.Errorf("%s: MaxGrant(%s) = %v; want %v", tc.what, name, got, tc.want)
			}
		}
	}
}
