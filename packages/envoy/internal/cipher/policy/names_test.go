package policy_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// dottedOfLength is a dotted name of exactly n characters in the namespace of alice
// (project_test.go), who owns each fixture of it: github.alice and a third label of the letter a.
func dottedOfLength(n int) string {
	const head = "github.alice."
	return head + strings.Repeat("a", n-len(head))
}

// storedAt is the agent-tier secret whose whole name in the store is id, written as the store
// holds it and not through a name, owned by owner and holding a value.
func storedAt(id, owner string) memory.Secret {
	return memory.Secret{Name: id, Tags: map[string]string{policy.TagOwner: owner, policy.TagTier: policy.TierAgent}, Value: "v"}
}

// refusedName fails t unless name is refused where a name comes in: NameToSlug and ParseDotted
// answer ErrNameInvalid, and the profiles file's reader refuses a profile of that name and a
// profile whose source is that name, naming the profile and the field.
func refusedName(t *testing.T, name string) {
	t.Helper()
	if slug, err := policy.NameToSlug(name); !errors.Is(err, policy.ErrNameInvalid) {
		t.Errorf("NameToSlug(%q) = %q, %v; want ErrNameInvalid", name, slug, err)
	}
	if dotted, err := policy.ParseDotted(name); !errors.Is(err, policy.ErrNameInvalid) {
		t.Errorf("ParseDotted(%q) = %+v, %v; want ErrNameInvalid", name, dotted, err)
	}
	for _, c := range []struct{ profile, field, entry string }{
		{name, "name", `{"name": "` + name + `", "source": "github.alice"}`},
		{"github.alice.read-all", "source", `{"name": "github.alice.read-all", "source": "` + name + `"}`},
	} {
		_, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(c.entry)))
		if want := `profiles[0] "` + c.profile + `": ` + c.field + " "; err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), policy.ErrNameInvalid.Error()) {
			t.Errorf("ParseProfiles of a profile whose %s is %q = %v; want a refusal that opens %q and says %q", c.field, name, err, want, policy.ErrNameInvalid)
		}
	}
}

func TestNameSlugRoundTrip(t *testing.T) {
	for name, slug := range map[string]string{"DEEL_API" + "_KEY": "deel-api-key", "A0": "a0", "A_B": "a-b"} {
		got, err := policy.NameToSlug(name)
		if err != nil || got != slug {
			t.Fatalf("NameToSlug(%q) = %q, %v; want %q", name, got, err, slug)
		}
		if back := policy.SlugToName(slug); back != name {
			t.Fatalf("SlugToName(%q) = %q, want %q", slug, back, name)
		}
	}
	for _, bad := range []string{"deel_api_key", "_X", "A__B", "A-B", ""} {
		if _, err := policy.NameToSlug(bad); !errors.Is(err, policy.ErrNameInvalid) {
			t.Fatalf("NameToSlug(%q) = %v, want ErrNameInvalid", bad, err)
		}
	}
}

// TestADottedNameRoundTripsThroughItsStoreID: each stored name below, among them a name of exactly
// the 200 characters a dotted name may have, maps to its store id, the name with each dot an
// underscore, and back to the one name, through NameToSlug, SlugToName and DisplayName under
// either store's prefix; no two names share an id, so github.legion-x and github-legion.x, which
// differ only where a hyphen and a dot change places, are two secrets; and a store holding each id
// serves it under its dotted name. The uppercase name's id is its lowercase, hyphenated slug. The
// names after the stored ones, an access word or a profile, are names and have no id: each parses
// into its kind, its namespace and the labels after them, and none is loaded.
//
// Each fixture's owner is the person its namespace names, but in the namespaces legion and acme,
// which are the deployment's own: the test's profiles file declares them, and their fixtures are
// owned by shared.
// If this test fails because it is brittle, delete it.
func TestADottedNameRoundTripsThroughItsStoreID(t *testing.T) {
	longest := dottedOfLength(policy.MaxDottedName)
	stored := []struct{ name, slug, owner string }{
		{"github.legion", "github_legion", policy.OwnerShared},
		{"github.alice", "github_alice", alice},
		{"slack.legion", "slack_legion", policy.OwnerShared},
		{"datadog.acme.read", "datadog_acme_read", policy.OwnerShared},
		{"github.legion-x", "github_legion-x", "legion-x@example.com"},
		{"github-legion.x", "github-legion_x", "x@example.com"},
		{longest, strings.ReplaceAll(longest, ".", "_"), alice},
		{"TYPESAFE_API_KEY", "typesafe-api-key", policy.OwnerShared},
	}
	store, names := memory.New(), map[string]string{}
	for _, row := range stored {
		if slug, err := policy.NameToSlug(row.name); err != nil || slug != row.slug {
			t.Errorf("NameToSlug(%q) = %q, %v; want %q", row.name, slug, err, row.slug)
		}
		if back := policy.SlugToName(row.slug); back != row.name {
			t.Errorf("SlugToName(%q) = %q; want %q", row.slug, back, row.name)
		}
		for _, prefix := range []string{"dev/agent-secrets/", "projects/1/secrets/agent-secrets-"} {
			if got := policy.DisplayName(prefix, prefix+row.slug); got != row.name {
				t.Errorf("DisplayName(%q, %q) = %q; want %q", prefix, prefix+row.slug, got, row.name)
			}
		}
		if other, taken := names[row.slug]; taken {
			t.Errorf("%s and %s share the store id %s", other, row.name, row.slug)
		}
		names[row.slug] = row.name
		store.Put(storedAt(policytest.Prefix+row.slug, row.owner))
	}
	loader := policytest.Loader(store)
	loader.Profiles = policytest.Profiles(t, policytest.Declaring(policytest.ProfilesFile(), "legion", "acme"))
	set, err := loader.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, row := range stored {
		if got, served := set.Secrets[row.name]; !served || got.Name != row.name || got.Source != memory.Source(policytest.Prefix+row.slug) {
			t.Errorf("the load serves %s as %+v (served %t, refused %+v); want it served under that name from the id %s", row.name, got, served, set.Refused[policytest.Prefix+row.slug], row.slug)
		}
	}
	if len(set.Secrets) != len(stored) || len(set.Refused) != 0 {
		t.Errorf("the load serves %d secrets and refuses %+v; want the %d stored names served and none refused", len(set.Secrets), set.Refused, len(stored))
	}

	for _, row := range []struct {
		name string
		want policy.Dotted
	}{
		{"github.legion.push", policy.Dotted{Kind: "github", Namespace: "legion", Rest: []string{"push"}}},
		{"github.legion.verdict", policy.Dotted{Kind: "github", Namespace: "legion", Rest: []string{"verdict"}}},
		{"github.alice.write", policy.Dotted{Kind: "github", Namespace: "alice", Rest: []string{"write"}}},
		{"datadog.acme.read.only", policy.Dotted{Kind: "datadog", Namespace: "acme", Rest: []string{"read", "only"}}},
		{"github.legion", policy.Dotted{Kind: "github", Namespace: "legion"}},
	} {
		got, err := policy.ParseDotted(row.name)
		if err != nil || !reflect.DeepEqual(got, row.want) || got.String() != row.name {
			t.Errorf("ParseDotted(%q) = %+v, %v, written back as %q; want %+v, written back as the name", row.name, got, err, got.String(), row.want)
		}
		if _, err := policy.NameToSlug(row.name); err != nil {
			t.Errorf("NameToSlug(%q) = %v; want a name a caller can ask for", row.name, err)
		}
	}
}

// TestALabelWithAnUnderscoreIsRefused: a dotted name whose label holds an underscore is refused
// where a name comes in, and by the profiles file's reader for a profile's name and its source.
// Such a name reaches no load, because an underscore in a store id is the dot. The refusal says the
// rule and does not repeat the label: a name is where a person who pasted a value puts it.
func TestALabelWithAnUnderscoreIsRefused(t *testing.T) {
	const name = "github.leg_ion"
	refusedName(t, name)
	if _, err := policy.NameToSlug(name); err == nil || strings.Contains(err.Error(), "leg_ion") {
		t.Errorf("NameToSlug(%q) = %v; want a refusal that does not repeat the label", name, err)
	}
}

// TestANameOf201CharactersIsRefused: a dotted name one character past the 200 a dotted name may
// have is refused where a name comes in and by the profiles file's reader, and the store id of
// such a name is refused at the load, name-malformed, while a name of exactly 200 characters is a
// name.
// If this test fails because it is brittle, delete it.
func TestANameOf201CharactersIsRefused(t *testing.T) {
	if _, err := policy.NameToSlug(dottedOfLength(policy.MaxDottedName)); err != nil {
		t.Fatalf("NameToSlug(a dotted name of %d characters) = %v; want a name", policy.MaxDottedName, err)
	}
	name := dottedOfLength(policy.MaxDottedName + 1)
	refusedName(t, name)

	id := policytest.Prefix + strings.ReplaceAll(name, ".", "_")
	set, err := policytest.Loader(memory.New(storedAt(id, alice))).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := (policy.Refusal{Reason: policy.ReasonNameMalformed, Owner: alice}); len(set.Secrets) != 0 || set.Refused[id] != want {
		t.Errorf("the load of the id of a %d-character name serves %+v and refuses %+v; want it refused %+v", len(name), set.Secrets, set.Refused, want)
	}
}

// TestAMalformedDottedNameIsRefused: a name that is not two or more labels, each a lowercase
// letter and then lowercase letters, digits and single hyphens that end in none, is no dotted
// name, through ParseDotted and through NameToSlug. The control is a name that takes each
// character a label may hold.
func TestAMalformedDottedNameIsRefused(t *testing.T) {
	for _, name := range []string{"github", "github.", ".github", "github..legion", "Github.legion", "github.1x", "github.-x", "github.x-", "github.x--y"} {
		if dotted, err := policy.ParseDotted(name); !errors.Is(err, policy.ErrNameInvalid) {
			t.Errorf("ParseDotted(%q) = %+v, %v; want ErrNameInvalid", name, dotted, err)
		}
		if slug, err := policy.NameToSlug(name); !errors.Is(err, policy.ErrNameInvalid) {
			t.Errorf("NameToSlug(%q) = %q, %v; want ErrNameInvalid", name, slug, err)
		}
	}
	const valid = "git-hub2.x-1.y"
	if slug, err := policy.NameToSlug(valid); err != nil || slug != "git-hub2_x-1_y" {
		t.Errorf("NameToSlug(%q) = %q, %v; want git-hub2_x-1_y", valid, slug, err)
	}
}

// TestDisplayNameIsTheNameASessionAsksFor: a store name under the prefix whose slug maps back to
// a name of either form displays as that name, on either store's shape of name: a slug of hyphens
// as the uppercase name, a slug that holds an underscore as the dotted name. One whose slug maps to
// none (an uppercase letter, two hyphens, a label that is empty or starts with a hyphen) displays
// as the store's whole name.
// If this test fails because it is brittle, delete it.
func TestDisplayNameIsTheNameASessionAsksFor(t *testing.T) {
	for _, c := range []struct{ prefix, id, want string }{
		{"dev/agent-secrets/", "dev/agent-secrets/deel-api-key", "DEEL_API" + "_KEY"},
		{"projects/1/secrets/agent-secrets-", "projects/1/secrets/agent-secrets-a-b", "A_B"},
		{"dev/agent-secrets/", "dev/agent-secrets/deel_api_key", "deel.api.key"},
		{"dev/agent-secrets/", "dev/agent-secrets/github_legion", "github.legion"},
		{"projects/1/secrets/agent-secrets-", "projects/1/secrets/agent-secrets-github_legion-x", "github.legion-x"},
		{"dev/agent-secrets/", "dev/agent-secrets/Deel-key", "dev/agent-secrets/Deel-key"},
		{"dev/agent-secrets/", "dev/agent-secrets/a--b", "dev/agent-secrets/a--b"},
		{"dev/agent-secrets/", "dev/agent-secrets/github__x", "dev/agent-secrets/github__x"},
		{"dev/agent-secrets/", "dev/agent-secrets/github_", "dev/agent-secrets/github_"},
		{"projects/1/secrets/agent-secrets-", "projects/1/secrets/agent-secrets-github_-x", "projects/1/secrets/agent-secrets-github_-x"},
		{"projects/1/secrets/agent-secrets-", "projects/1/secrets/agent-secrets-github_Legion", "projects/1/secrets/agent-secrets-github_Legion"},
	} {
		if got := policy.DisplayName(c.prefix, c.id); got != c.want {
			t.Errorf("DisplayName(%q, %q) = %q, want %q", c.prefix, c.id, got, c.want)
		}
	}
}
