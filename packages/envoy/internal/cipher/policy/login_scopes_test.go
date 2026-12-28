package policy_test

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// TestAScopesTagOnAGoogleLoginIsServedOnlyWhenAPersonOwnsIt: on a person's google-login secret the
// scopes tag declares what that person's login was consented for, which the minter holds every
// token of it to, together with the owner's account. A login no person owns has no one account a
// token could be held to, and a stored secret mints nothing, so the tag on either would check
// nothing while saying it did, and is refused as on every other type.
func TestAScopesTagOnAGoogleLoginIsServedOnlyWhenAPersonOwnsIt(t *testing.T) {
	const declared = "cloud-platform.read-only userinfo.email"
	for _, c := range []struct {
		name string
		set  policy.TagSet
		want string
	}{
		{"a person's login", policy.TagSet{Type: policy.TypeGoogleLogin, Owner: "ada@example.com", Tier: policy.TierAgent, Scopes: declared}, ""},
		{"a group's login", policy.TagSet{Type: policy.TypeGoogleLogin, Owner: "group:approvers@example.com", Tier: policy.TierAgent, Scopes: declared}, policy.ReasonScopesType},
		{"a shared login", policy.TagSet{Type: policy.TypeGoogleLogin, Owner: policy.OwnerShared, Tier: policy.TierHuman, Scopes: declared}, policy.ReasonScopesType},
		{"a service's login", policy.TagSet{Type: policy.TypeGoogleLogin, Owner: "legion-daemon", Tier: policy.TierAgent, Scopes: declared}, policy.ReasonScopesType},
		{"a person's stored secret", policy.TagSet{Owner: "ada@example.com", Tier: policy.TierAgent, Scopes: declared}, policy.ReasonScopesType},
	} {
		if got := policy.TagRules(c.set); got != c.want {
			t.Errorf("%s: TagRules = %q, want %q", c.name, got, c.want)
		}
	}

	login := policytest.TypeSecret("GCLOUD_READ_ADA", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
	login.Tags[policy.TagScopes] = "userinfo.email  cloud-platform.read-only"
	set, err := policytest.Loader(memory.New(login)).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	served, ok := set.Secrets["GCLOUD_READ_ADA"]
	if !ok {
		t.Fatalf("GCLOUD_READ_ADA was refused %+v; want it served", set.Refused)
	}
	want := []string{"https://www.googleapis.com/auth/cloud-platform.read-only", "https://www.googleapis.com/auth/userinfo.email"}
	if served.Scopes != declared || !slices.Equal(served.ScopeURLs(), want) {
		t.Fatalf("GCLOUD_READ_ADA is served with scopes %q (%v); want %q, the URLs %v", served.Scopes, served.ScopeURLs(), declared, want)
	}
}
