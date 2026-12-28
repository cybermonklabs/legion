package policy_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// TestAUserDataSecretNamesWhoMayHoldAPrefix: a userdata secret names its requesters, people and
// groups alone, since its token is a person's own prefix and a service's pod acts for no person;
// it may be shared at agent tier, carries no scopes, and needs no max-grant, since each release
// mints a token that lives an hour at most. A valid one loads and is served as its type, and its
// token is minted, so a kind that mints takes it.
func TestAUserDataSecretNamesWhoMayHoldAPrefix(t *testing.T) {
	userData := func(change func(*policy.TagSet)) policy.TagSet {
		set := policy.TagSet{Type: policy.TypeUserData, Owner: policy.OwnerShared, Tier: policy.TierAgent, Requesters: approversOwner + " " + reviewersOwner}
		if change != nil {
			change(&set)
		}
		return set
	}
	for _, c := range []struct {
		name  string
		set   policy.TagSet
		want  string
		fault policy.RequesterFault
	}{
		{"shared, two groups, agent tier", userData(nil), "", policy.RequesterFaultNone},
		{"a person and a group", userData(func(s *policy.TagSet) { s.Requesters = "ada@example.com " + approversOwner }), "", policy.RequesterFaultNone},
		{"a group's own, human tier", userData(func(s *policy.TagSet) {
			s.Owner, s.Tier, s.Requesters = approversOwner, policy.TierHuman, approversOwner
		}), "", policy.RequesterFaultNone},
		{"no requesters", userData(func(s *policy.TagSet) { s.Requesters = "" }), policy.ReasonRequestersNotOwner, policy.RequesterFaultUserDataUnlisted},
		{"a service among them", userData(func(s *policy.TagSet) { s.Requesters = approversOwner + " legion-daemon" }), policy.ReasonRequestersNotOwner, policy.RequesterFaultUserDataService},
		{"a service at human tier", userData(func(s *policy.TagSet) { s.Tier, s.Requesters = policy.TierHuman, "legion-daemon" }), policy.ReasonRequestersNotOwner, policy.RequesterFaultUserDataService},
		{"scopes", userData(func(s *policy.TagSet) { s.Scopes = "devstorage.read_write" }), policy.ReasonScopesType, policy.RequesterFaultNone},
	} {
		if got := policy.TagRules(c.set); got != c.want {
			t.Errorf("%s: TagRules = %q, want %q", c.name, got, c.want)
		}
		if got := policy.RequesterRule(c.set); got != c.fault {
			t.Errorf("%s: RequesterRule = %v, want %v", c.name, got, c.fault)
		}
	}
	if !policy.ValidType(policy.TypeUserData) {
		t.Fatalf("ValidType(%q) = false", policy.TypeUserData)
	}
	if way, ok := policy.WayOf(proxyrules.Kind{Name: "storage", Ways: []string{proxyrules.WayMint}}, policy.TypeUserData); !ok || way != proxyrules.WayMint {
		t.Fatalf("WayOf(a minting kind, %s) = %q, %v; want %s", policy.TypeUserData, way, ok, proxyrules.WayMint)
	}

	shared := policytest.TypeSecret("USER_DATA", policy.OwnerShared, policy.TierAgent, policy.TypeUserData, policytest.TypeValue(policy.TypeUserData))
	shared.Tags[policy.TagRequesters] = approversOwner + " " + reviewersOwner
	unlisted := policytest.TypeSecret("UNLISTED_DATA", policy.OwnerShared, policy.TierAgent, policy.TypeUserData, policytest.TypeValue(policy.TypeUserData))
	delete(unlisted.Tags, policy.TagRequesters)
	set := loadOnly(t, memory.New(shared, unlisted))
	if secret, served := set.Secrets["USER_DATA"]; !served || secret.Type() != policy.TypeUserData {
		t.Fatalf("USER_DATA = %+v, served %v, refused %v; want it served as %s", secret, served, set.Refused, policy.TypeUserData)
	}
	if refusal, refused := set.Refused[policytest.ID("UNLISTED_DATA")]; !refused || refusal.Reason != policy.ReasonRequestersNotOwner {
		t.Fatalf("UNLISTED_DATA refused %+v (%v), want %s", refusal, refused, policy.ReasonRequestersNotOwner)
	}
	for _, value := range []string{
		`{"service_account":"robot-1@acme-deployment.iam.gserviceaccount.com","bucket":"acme.user.data","domain":"example.com"}`,
		`{"service_account":"robot-1@acme-deployment.iam.gserviceaccount.com","bucket":"acme-user-data","domain":"exa'mple.com"}`,
		`{"service_account":"robot-1@acme-deployment.iam.gserviceaccount.com","bucket":"acme-user-data"}`,
	} {
		if err := policy.DecodeValue(policy.TypeUserData, value); err == nil {
			t.Fatalf("DecodeValue took the userdata value %s", value)
		}
	}
}
