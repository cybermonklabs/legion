package policy_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
)

func checkProjectRequesterGuard(t *testing.T) {
	const guardOutsider = "mallory@example.com"
	set := checkGuardedSecrets(t, "rollback-guard:project-tags", true, []guardSecretCase{
		{name: "STORED", owner: policy.OwnerShared, tier: policy.TierAgent, tags: map[string]string{policy.TagProject: "PRIV"}},
		{name: "LISTED", owner: guardOwner, tier: policy.TierHuman, requesters: guardOwner,
			tags: map[string]string{policy.TagProject: "PRIV"}},
		{name: "ADMIN", owner: guardOwner, tier: policy.TierHuman, requesters: guardOwner,
			tags: map[string]string{policy.TagProject: "PRIV", policy.TagAdmin: policy.AdminTrue, policy.TagMaxGrant: "1h"}},
		{name: "APP", owner: policy.OwnerShared, tier: policy.TierAgent,
			tags: map[string]string{policy.TagProject: "PRIV", "kind": "github-app", policy.TagRollbackGuard: "kind-secret", policy.TagGitHubOwners: policytest.FixtureGitHubOwners}},
		{name: "ACCOUNT", owner: guardOwner, tier: policy.TierHuman, requesters: guardOwner,
			tags: map[string]string{policy.TagProject: "PRIV", "kind": "google-service-account", policy.TagRollbackGuard: "kind-secret", policy.TagMaxGrant: policytest.FixtureMaxGrant}},
		{name: "CHANNELS", owner: policy.OwnerShared, tier: policy.TierAgent,
			tags: map[string]string{policy.TagProjectChannels: "slack"}},
		{name: "SLACK", owner: policy.OwnerShared, tier: policy.TierAgent,
			tags: map[string]string{policy.TagProject: "PRIV", policy.TagProjectChannels: "slack", policy.TagDefaultGrant: policy.DefaultGrantSession, "shape": "token"}},
	})

	privStates := map[string]policy.ProjectState{"PRIV": policy.ProjectPrivate}
	for _, c := range []struct {
		name, why string
		requester policy.Requester
		outcome   string
		reason    string
	}{
		{"GUARDED_STORED", "a requesters tag holding the guard alone is no list", policy.Requester{Operator: guardOutsider, Projects: []string{"PRIV"}, Named: []string{"PRIV"}, ProjectStates: privStates}, policy.Automatic, ""},
		{"GUARDED_STORED", "the project rule still decides", policy.Requester{Operator: guardOutsider, ProjectStates: privStates}, policy.Deny, policy.ReasonProjectNotNamed},
		{"GUARDED_LISTED", "a real list beside the guard keeps its meaning", policy.Requester{Operator: guardOutsider, Projects: []string{"PRIV"}, Named: []string{"PRIV"}, ProjectStates: privStates}, policy.Deny, policy.ReasonRequesterNotListed},
		{"GUARDED_LISTED", "the person the list names asks as before", policy.Requester{Operator: guardOwner, Projects: []string{"PRIV"}, Named: []string{"PRIV"}, ProjectStates: privStates}, policy.Approval, ""},
	} {
		d, err := set.Evaluate(c.name, c.requester)
		if err != nil || d.Outcome != c.outcome || d.Reason != c.reason {
			t.Errorf("Evaluate(%s, %+v) = %+v, %v; want %s %s: %s", c.name, c.requester, d, err, c.outcome, c.reason, c.why)
		}
	}
}

// TestSplitGuardsAndWithGuards: each guard entry is taken out of a requesters tag wherever it
// stands, the rest answered single-spaced and each guard reported apart; a tag holding neither is
// answered unchanged, so a requesters tag no guard was written into reaches ParseRequesters exactly
// as the store holds it, and a guard joined to an entry by a comma is no guard. WithGuards writes
// the list, then the project guard, then the kinds guard, each named one once and each not named
// none, single-spaced, whatever guards and spacing the list it is given holds.
func TestSplitGuardsAndWithGuards(t *testing.T) {
	project, kinds := policy.RequestersRollbackGuard, policy.KindsRollbackGuard
	for _, c := range []struct {
		raw, rest     string
		project, kind bool
	}{
		{project, "", true, false},
		{kinds, "", false, true},
		{project + " " + kinds, "", true, true},
		{"carol@example.com " + project, "carol@example.com", true, false},
		{project + "  carol@example.com\tsvc", "carol@example.com svc", true, false},
		{"carol@example.com " + project + " " + project, "carol@example.com", true, false},
		{kinds + "  ada@example.com\tlegion-daemon", "ada@example.com legion-daemon", false, true},
		{"ada@example.com " + kinds + " " + project, "ada@example.com", true, true},
		{"carol@example.com  svc", "carol@example.com  svc", false, false},
		{"", "", false, false},
		{"carol@example.com," + project, "carol@example.com," + project, false, false},
		{"ada@example.com," + kinds, "ada@example.com," + kinds, false, false},
	} {
		rest, gotProject, gotKinds := policy.SplitGuards(c.raw)
		if rest != c.rest || gotProject != c.project || gotKinds != c.kind {
			t.Errorf("SplitGuards(%q) = %q, %v, %v; want %q, %v, %v", c.raw, rest, gotProject, gotKinds, c.rest, c.project, c.kind)
		}
	}
	for _, c := range []struct {
		list          string
		project, kind bool
		want          string
	}{
		{"", false, false, ""},
		{"", true, false, project},
		{"", false, true, kinds},
		{"", true, true, project + " " + kinds},
		{"carol@example.com", true, false, "carol@example.com " + project},
		{"carol@example.com", true, true, "carol@example.com " + project + " " + kinds},
		{"carol@example.com " + kinds, true, true, "carol@example.com " + project + " " + kinds},
		{kinds + " carol@example.com  " + project, true, true, "carol@example.com " + project + " " + kinds},
		{"carol@example.com " + project + " " + project, true, false, "carol@example.com " + project},
		{"carol@example.com " + project + " " + kinds, false, true, "carol@example.com " + kinds},
		{"carol@example.com\t" + project + " " + kinds, false, false, "carol@example.com"},
		{project + " " + kinds, false, false, ""},
	} {
		if got := policy.WithGuards(c.list, c.project, c.kind); got != c.want {
			t.Errorf("WithGuards(%q, %v, %v) = %q, want %q", c.list, c.project, c.kind, got, c.want)
		}
	}
}
