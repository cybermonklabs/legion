package policy_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
)

// TestParseContainerKindsHoldsEachKindToWhatItsContainersNeed: a declared kind is read with its
// lists as the broker serves them, and each entry a container of it could not be written or served
// from is refused, naming the setting, the entry and what is wrong.
// If this test fails because it is brittle, delete it.
func TestParseContainerKindsHoldsEachKindToWhatItsContainersNeed(t *testing.T) {
	kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", `[
		{"kind": "github", "type": "github-app", "tiers": ["agent"], "github_owners": "Acme  ada"},
		{"kind": "gitlabtoken", "type": "", "tiers": ["agent", "human"]},
		{"kind": "gcloudread", "type": "google-login", "tiers": ["agent"], "scopes": "userinfo.email cloud-platform.read-only"}]`)
	if err != nil {
		t.Fatalf("ParseContainerKinds: %v", err)
	}
	if len(kinds) != 3 || kinds[0].GitHubOwners != "acme ada" || kinds[2].Scopes != "cloud-platform.read-only userinfo.email" || kinds[1].Tiers[1] != policy.TierHuman {
		t.Fatalf("ParseContainerKinds = %+v, want three kinds with their lists as ParseGitHubOwners and ParseScopes answer them", kinds)
	}
	if kinds, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", " "); err != nil || kinds != nil {
		t.Fatalf("ParseContainerKinds of white space = %v, %v; want no kinds", kinds, err)
	}
	for _, c := range []struct{ name, value, says string }{
		{"no list", `{"kind": "github"}`, "JSON list"},
		{"a field no kind holds", `[{"kind": "x", "type": "", "tiers": ["agent"], "owner": "ada@example.com"}]`, `"owner"`},
		{"no type", `[{"kind": "x", "tiers": ["agent"]}]`, "names no type"},
		{"a kind with a hyphen", `[{"kind": "github-token", "type": "", "tiers": ["agent"]}]`, "one lowercase word"},
		{"a type no person stores", `[{"kind": "x", "type": "google-service-account", "tiers": ["agent"]}]`, "google-service-account"},
		{"no tiers", `[{"kind": "x", "type": "", "tiers": []}]`, "names no tiers"},
		{"an unknown tier", `[{"kind": "x", "type": "", "tiers": ["robot"]}]`, `"robot"`},
		{"a tier twice", `[{"kind": "x", "type": "", "tiers": ["agent", "agent"]}]`, "twice"},
		{"a login with no scopes", `[{"kind": "x", "type": "google-login", "tiers": ["agent"]}]`, "names no scopes"},
		{"scopes on a stored value", `[{"kind": "x", "type": "", "tiers": ["agent"], "scopes": "cloud-platform"}]`, "only a google-login"},
		{"an App with no owners", `[{"kind": "github", "type": "github-app", "tiers": ["agent"]}]`, "names no github_owners"},
		{"an App under another kind than github", `[{"kind": "ghapp", "type": "github-app", "tiers": ["agent"], "github_owners": "acme"}]`, "name the kind github"},
		{"owners on a login", `[{"kind": "x", "type": "google-login", "tiers": ["agent"], "scopes": "openid", "github_owners": "acme"}]`, "only a github-app"},
		{"a whole scope URL", `[{"kind": "x", "type": "google-login", "tiers": ["agent"], "scopes": "https://www.googleapis.com/auth/cloud-platform"}]`, "scopes"},
		{"a kind twice", `[{"kind": "x", "type": "", "tiers": ["agent"]}, {"kind": "x", "type": "", "tiers": ["human"]}]`, "declared twice"},
	} {
		_, err := policy.ParseContainerKinds("BROKER_PERSON_CONTAINERS", c.value)
		if err == nil || !strings.Contains(err.Error(), "BROKER_PERSON_CONTAINERS") || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: ParseContainerKinds = %v; want a refusal naming the setting and %q", c.name, err, c.says)
		}
	}
}

// TestAContainersTagsAreItsKindsAndItsOwners: a container carries its owner and tier, its kind as
// its proxy tag, its kind's type and lists, and the kinds' rollback guard in its requesters tag,
// beside whatever list that tag already held.
// If this test fails because it is brittle, delete it.
func TestAContainersTagsAreItsKindsAndItsOwners(t *testing.T) {
	login := policy.ContainerKind{Kind: "gcloudread", Type: policy.TypeGoogleLogin, Tiers: []string{policy.TierAgent}, Scopes: "cloud-platform.read-only userinfo.email"}
	want := map[string]string{
		policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent, policy.TagProxy: "gcloudread",
		policy.TagType: policy.TypeGoogleLogin, policy.TagScopes: "cloud-platform.read-only userinfo.email",
		policy.TagRequesters: policy.WithGuards("", false, true),
	}
	if got := login.Tags("ada@example.com", policy.TierAgent, ""); !maps.Equal(got, want) {
		t.Fatalf("Tags = %v, want %v", got, want)
	}
	stored := policy.ContainerKind{Kind: "githubtoken", Tiers: []string{policy.TierAgent}}
	got := stored.Tags("ada@example.com", policy.TierHuman, "ada@example.com")
	if _, typed := got[policy.TagType]; typed || got[policy.TagRequesters] != policy.WithGuards("ada@example.com", false, true) {
		t.Fatalf("Tags of a stored kind over a held list = %v, want no type and the list kept beside the guard", got)
	}
}
