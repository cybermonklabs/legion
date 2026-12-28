package cedarpolicy_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy/cedarpolicytest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestEveryPolicyOfThePageIsAccepted: each example passes the two checks the write path makes of a
// policy's text, strict validation against the schema and the annotation rules.
func TestEveryPolicyOfThePageIsAccepted(t *testing.T) {
	for name, text := range cedarpolicytest.Policies(t) {
		parsed, err := cedarpolicy.ParsePolicy("team/"+name, text)
		if err != nil {
			t.Errorf("%s.cedar: %v", name, err)
			continue
		}
		if err := cedarpolicy.CheckAnnotations(parsed); err != nil {
			t.Errorf("%s.cedar: %v", name, err)
		}
	}
}

const widgetsOwner = "ada@example.com"

var (
	widgetsOwnerSession = policy.Requester{Holder: "person:" + widgetsOwner, Operator: widgetsOwner, Person: true}
	widgetsStranger     = policy.Requester{Holder: "enrollment:stranger"}
	untilSessionEnds    = policy.Lifetime{Session: true}
)

// convertedWidgets is what the conversion writes for the credential and the profile the page's
// examples name, with the max-grant and judge tags given, on a deployment that answered the github_app
// field for that credential.
func convertedWidgets(t *testing.T, maxGrant time.Duration, judge uint32) policyrev.Rows {
	t.Helper()
	app := policy.Secret{Name: "WIDGETS_APP", Source: policy.TypeSource(policy.TypeGitHubApp, "store/widgets"), Owner: widgetsOwner, Tier: policy.TierAgent, GitHubOwners: "acme"}
	read := app
	read.Name, read.MaxGrant, read.Judge = "WIDGETS_READ", maxGrant, judge
	read.Profile = &policy.Profile{Name: read.Name, Source: app.Name, GitHub: &policy.GitHubBlock{
		Accounts: []string{"acme"}, Permissions: map[string]string{"pull_requests": "write"}, Value: "token",
	}}
	inputs := cedarconvert.Inputs{
		Set: policy.NewSet(map[string]policy.Secret{read.Name: read}), Sources: map[string]policy.Secret{app.Name: app},
		Owners: map[string]string{app.Name: widgetsOwner}, AppIDs: map[string]string{app.Name: "321"},
	}
	inputs.Legacy.FieldSecrets = []string{app.Name}
	change, err := cedarconvert.Convert(inputs)
	if err != nil {
		t.Fatal(err)
	}
	return change.Put
}

// permitted is whether rows give requester a grant of the profile at kind, for lifetime.
func permitted(t *testing.T, rows policyrev.Rows, requester policy.Requester, kind string, lifetime policy.Lifetime) bool {
	t.Helper()
	snapshot, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	answer := snapshot.Compiled().Authorize(cedarpolicy.Request{
		Action: policy.ActionUse, Name: "WIDGETS_READ", ResourceType: "Profile", Requester: requester, Decision: kind, Lifetime: lifetime,
	})
	if answer.Err != nil || len(answer.Errors) != 0 {
		t.Fatalf("Cedar could not decide a %s grant for %+v: %+v", kind, lifetime, answer)
	}
	return answer.Kind == kind
}

// TestLifetimePoliciesOfThePage: each lifetime example refuses the grants the page says it does, over
// the permits the conversion writes, which allow them all. The bare form is the page's first example
// with its test of context.session taken out: it still refuses a long grant and lets a session-long
// one through, which is the case the page warns of.
func TestLifetimePoliciesOfThePage(t *testing.T) {
	both := cedarpolicytest.Policy(t, "no-long-grants")
	for _, row := range []struct {
		name, text                     string
		untilSessionEnds, long, anHour bool
	}{
		{"no policy of the page", "", true, true, true},
		{"both kinds of grant", both, false, false, true},
		{"timed grants only", cedarpolicytest.Policy(t, "no-long-timed-grants"), true, false, true},
		{"the bare form", cedarpolicytest.Without(t, both, "context.session || "), true, false, true},
	} {
		rows := convertedWidgets(t, 0, 0)
		if row.text != "" {
			rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "team/lifetime", Effect: "forbid", Text: row.text})
		}
		for _, grant := range []struct {
			name     string
			lifetime policy.Lifetime
			want     bool
		}{
			{"until its session ends", untilSessionEnds, row.untilSessionEnds},
			{"for 12 hours", policy.Lifetime{Seconds: 12 * 3600}, row.long},
			{"for a second over an hour", policy.Lifetime{Seconds: 3601}, row.long},
			{"for an hour", policy.Lifetime{Seconds: 3600}, row.anHour},
		} {
			if got := permitted(t, rows, widgetsOwnerSession, policy.Automatic, grant.lifetime); got != grant.want {
				t.Errorf("%s: a grant %s is allowed: %t; want %t", row.name, grant.name, got, grant.want)
			}
		}
	}
}

// TestConvertedCapsReadASessionLongGrant: a converted max-grant cap refuses a grant that lasts until
// its session ends, at every kind. A converted judge cap has no such test, so alone it admits one:
// the broker gives a request the judge's own bound before it asks, as it did before the conversion
// (policygate's TestLifetimeEquivalencePerDecisionKind holds the two against each other).
func TestConvertedCapsReadASessionLongGrant(t *testing.T) {
	for _, row := range []struct {
		name             string
		maxGrant         time.Duration
		judge            uint32
		requester        policy.Requester
		kind             string
		cap              int
		untilSessionEnds bool
	}{
		{"max-grant, given at once", time.Hour, 0, widgetsOwnerSession, policy.Automatic, 3600, false},
		{"max-grant, approved by a person", time.Hour, 0, widgetsStranger, "person", 3600, false},
		{"max-grant, approved by the judge", 5 * time.Minute, 600, widgetsStranger, "judge", 300, false},
		{"judge under a longer max-grant", time.Hour, 600, widgetsStranger, "judge", 600, false},
		{"judge alone", 0, 600, widgetsStranger, "judge", 600, true},
	} {
		rows := convertedWidgets(t, row.maxGrant, row.judge)
		for _, grant := range []struct {
			name     string
			lifetime policy.Lifetime
			want     bool
		}{
			{"until its session ends", untilSessionEnds, row.untilSessionEnds},
			{"at the cap", policy.Lifetime{Seconds: row.cap}, true},
			{"a second over it", policy.Lifetime{Seconds: row.cap + 1}, false},
		} {
			if got := permitted(t, rows, row.requester, row.kind, grant.lifetime); got != grant.want {
				t.Errorf("%s: a grant %s is allowed: %t; want %t", row.name, grant.name, got, grant.want)
			}
		}
	}
}
