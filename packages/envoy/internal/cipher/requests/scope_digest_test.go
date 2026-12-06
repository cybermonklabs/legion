package requests

import (
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func TestTheScopeDigestCoversIdLifetimeAndEachNamesFingerprint(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"profile", "kind", "scopes_tag_of_an_unproxied_secret", "lifetime", "record_id", "served", "name_order", "unrelated_profile"} {
		t.Run(name, func(t *testing.T) {
			set := &policy.Set{Secrets: map[string]policy.Secret{"A": {Name: "A", Tier: policy.TierHuman, ProfileDigest: "first"}, "B": {Name: "B", Tier: policy.TierHuman, ProfileDigest: "second"}}}
			shown := RecordDetail{RecordID: "record-one", Identifiers: []string{"B", "A"}, LifetimeSeconds: new(600)}
			first := ScopeDigest(set, shown)
			changed := *set
			changed.Secrets = maps.Clone(set.Secrets)
			wantChange := true
			switch name {
			case "profile", "kind", "scopes_tag_of_an_unproxied_secret":
				secret := changed.Secrets["A"]
				secret.ProfileDigest = "changed-" + name
				changed.Secrets["A"] = secret
			case "lifetime":
				shown.LifetimeSeconds = new(900)
			case "record_id":
				shown.RecordID = "record-two"
			case "served":
				delete(changed.Secrets, "A")
			case "name_order":
				shown.Identifiers = []string{"A", "B"}
				wantChange = false
			case "unrelated_profile":
				changed.Secrets["C"] = policy.Secret{ProfileDigest: "unrelated"}
				wantChange = false
			}
			after := ScopeDigest(&changed, shown)
			if (first != after) != wantChange {
				t.Fatalf("scope digest before=%s after=%s; change=%v, want %v", first, after, first != after, wantChange)
			}
			if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first) {
				t.Fatalf("digest %q is not 64 lowercase hex", first)
			}
		})
	}
	t.Run("default_lifetime_for_approval_and_denial", func(t *testing.T) {
		set := &policy.Set{Secrets: map[string]policy.Secret{"A": {Tier: policy.TierHuman}}}
		d := RecordDetail{RecordID: "r", Identifiers: []string{"A"}}
		first := ScopeDigest(set, d)
		d.LifetimeSeconds = new(900)
		if ScopeDigest(set, d) != first {
			t.Fatal("an absent lifetime did not use the policy's fifteen-minute default")
		}
		d.LifetimeSeconds = nil
		set.Secrets["A"] = policy.Secret{Tier: policy.TierHuman, SessionDefault: true}
		if ScopeDigest(set, d) == first {
			t.Fatal("session lifetime equals fifteen minutes")
		}
	})
}

func scopeKindSet(t *testing.T, k proxyrules.Kind, other proxyrules.Kind) *policy.Set {
	t.Helper()
	raw, err := json.Marshal([]proxyrules.Kind{k, other})
	if err != nil {
		t.Fatal(err)
	}
	secret := policytest.Proxied(policytest.Secret("TOKEN", "ada@example.com", policy.TierHuman, "value"), k.Name)
	secret.Tags[policy.TagMaxGrant] = "30m"
	set := policytest.ProfiledCurrent(t, memory.New(secret), policytest.KindsFileOf(string(raw))).Get()
	if _, ok := set.Secrets["TOKEN"]; !ok {
		t.Fatalf("fixture TOKEN is not served: %+v", set.Refused)
	}
	return set
}

func TestEveryKindFieldIsInTheScopeDigest(t *testing.T) {
	t.Parallel()
	base := proxyrules.Kind{Name: "example", Hosts: []string{"api.example.com", "files.example.com"}, Headers: []string{"authorization"}, Variables: []string{"TOKEN"}, Ways: []string{"swap"}, Allow: []proxyrules.Allow{{Method: "GET", PathPrefix: "/v1/"}}, PlaceholderPrefix: "test_", MaxGrant: "1h"}
	other := proxyrules.Kind{Name: "other", Hosts: []string{"other.example.com"}, Ways: []string{"swap"}}
	d := RecordDetail{RecordID: "record", Identifiers: []string{"TOKEN"}, LifetimeSeconds: new(600)}
	digest := func(k, o proxyrules.Kind) string { return ScopeDigest(scopeKindSet(t, k, o), d) }
	first := digest(base, other)
	changes := map[string]any{"Name": "changed", "Hosts": []string{"new.example.com"}, "Headers": []string{"x-api-key"}, "Variables": []string{"OTHER_TOKEN"}, "Ways": []string{"swap", "mint"}, "Allow": []proxyrules.Allow{{Method: "POST", PathPrefix: "/v2/"}}, "PlaceholderPrefix": "other_", "MaxGrant": "2h"}
	typ := reflect.TypeOf(base)
	for field := range typ.NumField() {
		name := typ.Field(field).Name
		t.Run(name, func(t *testing.T) {
			value, ok := changes[name]
			if !ok {
				t.Fatalf("new Kind field %s needs a digest mutation", name)
			}
			changed := base
			reflect.ValueOf(&changed).Elem().Field(field).Set(reflect.ValueOf(value))
			if digest(changed, other) == first {
				t.Fatalf("Kind.%s changed without moving the scope digest", name)
			}
		})
	}
	for _, row := range []struct {
		name   string
		change func(*proxyrules.Kind, *proxyrules.Kind)
		equal  bool
	}{
		{"another_kind", func(_, o *proxyrules.Kind) { o.Hosts = []string{"new.other.example.com"} }, true},
		{"host_case_order_duplicates", func(k, _ *proxyrules.Kind) {
			k.Hosts = []string{"FILES.EXAMPLE.COM", "API.EXAMPLE.COM", "api.example.com"}
		}, true},
		{"headers_absent_equals_default", func(k, _ *proxyrules.Kind) { k.Headers = nil }, true},
		{"headers_empty_is_not_default", func(k, _ *proxyrules.Kind) { k.Headers = []string{} }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			k, o := base, other
			row.change(&k, &o)
			if (digest(k, o) == first) != row.equal {
				t.Fatalf("digest equality=%v, want %v", digest(k, o) == first, row.equal)
			}
		})
	}
	t.Run("allow_null_differs_from_empty", func(t *testing.T) {
		k := base
		k.Allow = nil
		null := digest(k, other)
		k.Allow = []proxyrules.Allow{}
		if digest(k, other) == null {
			t.Fatal("allow null equals []")
		}
	})
}
