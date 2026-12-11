package requests

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheScopeDigestCoversIdLifetimeAndEachNamesFingerprint: each row changes one input of the
// digest and holds every other. Most rows compare two names, A and B, served behind no kind with
// the fingerprints the row sets by hand (Secret.ProfileDigest), shown as one record with a
// lifetime. kind and scopes_tag_of_an_unproxied_secret need the policy to compute what they
// change, so each loads it twice: kind binds TOKEN to a kind whose hosts change and whose
// fingerprint does not, and scopes_tag_of_an_unproxied_secret changes the scopes tag of
// GOOGLE_TOKEN, a Google service account behind no kind, which reaches the digest through the
// fingerprint the policy computes from that tag alone.
func TestTheScopeDigestCoversIdLifetimeAndEachNamesFingerprint(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"profile", "kind", "scopes_tag_of_an_unproxied_secret", "lifetime", "record_id", "served", "name_order", "unrelated_profile"} {
		t.Run(name, func(t *testing.T) {
			before := &policy.Set{Secrets: map[string]policy.Secret{"A": {Name: "A", Tier: policy.TierHuman, ProfileDigest: "first"}, "B": {Name: "B", Tier: policy.TierHuman, ProfileDigest: "second"}}}
			after := &policy.Set{Secrets: maps.Clone(before.Secrets)}
			shown := RecordDetail{RecordID: "record-one", Identifiers: []string{"B", "A"}, LifetimeSeconds: new(600)}
			later := shown
			wantChange := true
			switch name {
			case "profile":
				secret := after.Secrets["A"]
				secret.ProfileDigest = "changed"
				after.Secrets["A"] = secret
			case "kind":
				base := proxyrules.Kind{Name: "example", Hosts: []string{"api.example.com"}, Ways: []string{"swap"}}
				wider := base
				wider.Hosts = []string{"api.example.com", "files.example.com"}
				other := proxyrules.Kind{Name: "other", Hosts: []string{"other.example.com"}, Ways: []string{"swap"}}
				before, after = scopeKindSet(t, base, other), scopeKindSet(t, wider, other)
				if was, is := before.Secrets["TOKEN"].ProfileDigest, after.Secrets["TOKEN"].ProfileDigest; was != is {
					t.Fatalf("the kind's new host changed TOKEN's fingerprint from %q to %q; the row changes the kind alone", was, is)
				}
				shown.Identifiers, later.Identifiers = []string{"TOKEN"}, []string{"TOKEN"}
			case "scopes_tag_of_an_unproxied_secret":
				before, after = googleScopesSet(t, "cloud-platform.read-only"), googleScopesSet(t, "cloud-platform")
				shown.Identifiers, later.Identifiers = []string{"GOOGLE_TOKEN"}, []string{"GOOGLE_TOKEN"}
			case "lifetime":
				later.LifetimeSeconds = new(900)
			case "record_id":
				later.RecordID = "record-two"
			case "served":
				delete(after.Secrets, "A")
			case "name_order":
				later.Identifiers = []string{"A", "B"}
				wantChange = false
			case "unrelated_profile":
				after.Secrets["C"] = policy.Secret{ProfileDigest: "unrelated"}
				wantChange = false
			}
			first, changed := scopeDigestOf(before, shown), scopeDigestOf(after, later)
			if (first != changed) != wantChange {
				t.Fatalf("scope digest before=%s after=%s; change=%v, want %v", first, changed, first != changed, wantChange)
			}
			if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first) {
				t.Fatalf("digest %q is not 64 lowercase hex", first)
			}
		})
	}
	t.Run("default_lifetime_for_approval_and_denial", func(t *testing.T) {
		set := &policy.Set{Secrets: map[string]policy.Secret{"A": {Tier: policy.TierHuman}}}
		d := RecordDetail{RecordID: "r", Identifiers: []string{"A"}}
		first := scopeDigestOf(set, d)
		d.LifetimeSeconds = new(900)
		if scopeDigestOf(set, d) != first {
			t.Fatal("an absent lifetime did not use the policy's fifteen-minute default")
		}
		d.LifetimeSeconds = nil
		set.Secrets["A"] = policy.Secret{Tier: policy.TierHuman, SessionDefault: true}
		if scopeDigestOf(set, d) == first {
			t.Fatal("session lifetime equals fifteen minutes")
		}
	})
}

// TestTheScopeDigestHoldsTheTarget: the digest holds the target the record's signed request names
// (RecordDetail.Target), its kind and its locations, so a decision shown one target commits for no
// other: each of R12's kinds gives a digest of its own, another resource of the kind, and GitHub's
// account form beside one of its repositories, move it, and a record of no target keeps the digest
// of the document with no target member, the one it had before the target was in it. The machine's
// own reads give one digest for a record: ReadRecord's, which the page shows beside the target each
// RecordProfile.Target names, RecordScope's, which the judge reads, and the one a decision compares.
func TestTheScopeDigestHoldsTheTarget(t *testing.T) {
	t.Parallel()
	set := &policy.Set{Secrets: map[string]policy.Secret{"A": {Name: "A", Tier: policy.TierHuman, ProfileDigest: "first"}}}
	shown := RecordDetail{RecordID: "record-one", Identifiers: []string{"A"}, LifetimeSeconds: new(600)}
	none := scopeDigestOf(set, shown)
	sum := sha256.Sum256([]byte(`{"id":"record-one","lifetime_seconds":600,"names":[{"kind":null,"name":"A","fingerprint":"first","served":true}]}`))
	if none != hex.EncodeToString(sum[:]) {
		t.Errorf("the digest of a record of no target = %s; want the digest of the document with no target member, %s", none, hex.EncodeToString(sum[:]))
	}
	seen := map[string]string{none: "no target"}
	for _, row := range []struct{ name, location string }{
		{"a github repository", "https://github.com/acme/widgets"},
		{"github's account form", "https://github.com/acme"},
		{"another github repository", "https://github.com/acme/site"},
		{"an azure resource group", azureRGA},
		{"another azure resource group", azureRGB},
		{"a google project", googlePA},
		{"another google project", googlePB},
		{"a tailscale device", tailscaleDA},
		{"another tailscale device", tailscaleDB},
	} {
		target, err := record.ParseTarget([]string{row.location})
		if err != nil {
			t.Fatalf("ParseTarget(%s): %v", row.location, err)
		}
		later := shown
		later.Target = target
		digest := scopeDigestOf(set, later)
		if other, taken := seen[digest]; taken {
			t.Errorf("%s gives the digest of %s; want one of its own", row.name, other)
		}
		seen[digest] = row.name
		if scopeDigestOf(set, later) != digest {
			t.Errorf("%s gives two digests; want one", row.name)
		}
	}

	m, enrollmentID, key, _ := newFixture(t)
	retag(t, m, kindedSecret("GOOGLE_KINDED", policy.TierHuman, record.TargetGoogleProject))
	pending, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, "GOOGLE_KINDED", googlePA), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(GOOGLE_KINDED --target p-a) = %+v, %v; want it pending with a record", pending, err)
	}
	read, err := m.ReadRecord(t.Context(), *pending.RecordID)
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	_, scoped, err := m.RecordScope(t.Context(), *pending.RecordID)
	if err != nil {
		t.Fatalf("RecordScope: %v", err)
	}
	untargeted := read
	untargeted.Target = record.Target{}
	if read.Target.Kind() != record.TargetGoogleProject || read.ScopeDigest != scoped || read.ScopeDigest != scopeDigestOf(m.Policy.Get(), read) || scopeDigestOf(m.Policy.Get(), untargeted) == scoped {
		t.Errorf("ReadRecord's target %+v and digest %s, RecordScope's %s; want the google target, one digest, and another digest without the target", read.Target, read.ScopeDigest, scoped)
	}
}

// scopeDigestOf is ScopeDigest of d's record id, names, signed lifetime and target.
func scopeDigestOf(set *policy.Set, d RecordDetail) string {
	return ScopeDigest(set, d.RecordID, d.Identifiers, d.LifetimeSeconds, d.Target)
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

// googleScopesSet is the policy of one secret, GOOGLE_TOKEN: a Google service account behind no
// kind, tagged with scopes (policy.TagScopes), as the policy serves it.
func googleScopesSet(t *testing.T, scopes string) *policy.Set {
	t.Helper()
	secret := policytest.TypeSecret("GOOGLE_TOKEN", "ada@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	secret.Tags[policy.TagScopes] = scopes
	set := policytest.Current(t, memory.New(secret)).Get()
	if _, ok := set.Secrets["GOOGLE_TOKEN"]; !ok {
		t.Fatalf("fixture GOOGLE_TOKEN is not served: %+v", set.Refused)
	}
	if kind := boundKind(set.ProxyRules(), "GOOGLE_TOKEN"); kind != nil {
		t.Fatalf("fixture GOOGLE_TOKEN is bound to kind %s; the row's secret is behind none", kind.Name)
	}
	return set
}

func TestEveryKindFieldIsInTheScopeDigest(t *testing.T) {
	t.Parallel()
	base := proxyrules.Kind{Name: "example", Hosts: []string{"api.example.com", "files.example.com"}, Headers: []string{"authorization"}, Variables: []string{"TOKEN"}, Ways: []string{"swap"}, Allow: []proxyrules.Allow{{Method: "GET", PathPrefix: "/v1/"}}, PlaceholderPrefix: "test_", MaxGrant: "1h"}
	other := proxyrules.Kind{Name: "other", Hosts: []string{"other.example.com"}, Ways: []string{"swap"}}
	d := RecordDetail{RecordID: "record", Identifiers: []string{"TOKEN"}, LifetimeSeconds: new(600)}
	digest := func(k, o proxyrules.Kind) string { return scopeDigestOf(scopeKindSet(t, k, o), d) }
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
