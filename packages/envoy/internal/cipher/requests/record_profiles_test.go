package requests

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestARecordsProfilesCarryTheirKindsScopeFromTheSetTheyWereReadIn: what the approval page prints
// of each name behind a kind comes from the one set recordProfiles reads, with the kind's name and
// the fingerprint: a stored secret behind a kind by its own tag carries the kind's hosts and its
// allow rows; a profile whose own allow names a host in every row carries those hosts alone, and
// one whose own allow holds no row carries no host; a profile behind a kind with no allow carries
// that nil allow; and a name behind no kind is left out. Read from another set, in which the
// tag-only secret's tag names another kind, each name carries that set's kind, so nothing of it is
// read from a policy other than the one given.
// If this test fails because it is brittle, delete it.
func TestARecordsProfilesCarryTheirKindsScopeFromTheSetTheyWereReadIn(t *testing.T) {
	t.Parallel()
	const kinds = `[` +
		`{"name": "deel", "hosts": ["api.deel.example"], "ways": ["swap"], "allow": [{"method": "GET", "pathPrefix": "/v1/payroll/"}]}, ` +
		`{"name": "open", "hosts": ["api.open.example", "uploads.open.example"], "ways": ["swap"]}]`
	file := policytest.KindsFileOf(kinds,
		`{"name": "NARROW_READ", "allow": [{"method": "GET", "pathPrefix": "/v1/", "host": "uploads.open.example"}]}`,
		`{"name": "SEALED_READ", "allow": []}`,
		`{"name": "WIDE_READ", "source": "WIDE_TOKEN", "proxy": "open"}`,
	)
	stored := func(deelKind string) *memory.Store {
		return memory.New(
			policytest.Proxied(policytest.Secret("DEEL_TOKEN", fixtureOperator, policy.TierHuman, "deel-v1"), deelKind),
			policytest.Narrowed(policytest.Proxied(policytest.Secret("NARROW_READ", fixtureOperator, policy.TierHuman, "narrow-v1"), "open")),
			policytest.Narrowed(policytest.Proxied(policytest.Secret("SEALED_READ", fixtureOperator, policy.TierHuman, "sealed-v1"), "open")),
			policytest.Secret("WIDE_TOKEN", fixtureOperator, policy.TierHuman, "wide-v1"),
			policytest.Secret("PLAIN_KEY", fixtureOperator, policy.TierHuman, "plain-v1"),
		)
	}
	details := func(names ...string) []record.AuthorizationDetail {
		out := make([]record.AuthorizationDetail, len(names))
		for i, name := range names {
			out[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}
		}
		return out
	}
	deelAllow := []proxyrules.Allow{{Method: "GET", PathPrefix: "/v1/payroll/"}}
	openHosts := []string{"api.open.example", "uploads.open.example"}
	for _, c := range []struct {
		deelKind string
		want     map[string]RecordProfile // by name: Kind, Hosts and Allow; the rest is compared apart
	}{
		{"deel", map[string]RecordProfile{
			"DEEL_TOKEN":  {Kind: "deel", Hosts: []string{"api.deel.example"}, Allow: deelAllow},
			"NARROW_READ": {Kind: "open", Hosts: []string{"uploads.open.example"}},
			"SEALED_READ": {Kind: "open", Hosts: []string{}},
			"WIDE_READ":   {Kind: "open", Hosts: openHosts},
		}},
		{"open", map[string]RecordProfile{
			"DEEL_TOKEN":  {Kind: "open", Hosts: openHosts},
			"NARROW_READ": {Kind: "open", Hosts: []string{"uploads.open.example"}},
			"SEALED_READ": {Kind: "open", Hosts: []string{}},
			"WIDE_READ":   {Kind: "open", Hosts: openHosts},
		}},
	} {
		t.Run("DEEL_TOKEN behind "+c.deelKind, func(t *testing.T) {
			set := policytest.ProfiledCurrent(t, stored(c.deelKind), file).Get()
			got := recordProfiles(set, details("DEEL_TOKEN", "NARROW_READ", "PLAIN_KEY", "SEALED_READ", "WIDE_READ"))
			var names []string
			for _, p := range got {
				names = append(names, p.Name)
				want, listed := c.want[p.Name]
				if !listed {
					t.Errorf("recordProfiles carries %s, which is behind no kind", p.Name)
					continue
				}
				served := set.Secrets[p.Name]
				if p.Kind != want.Kind || !reflect.DeepEqual(p.Hosts, want.Hosts) || !reflect.DeepEqual(p.Allow, want.Allow) {
					t.Errorf("%s = kind %q, hosts %#v, allow %#v; want kind %q, hosts %#v, allow %#v", p.Name, p.Kind, p.Hosts, p.Allow, want.Kind, want.Hosts, want.Allow)
				}
				if p.Digest != served.ProfileDigest || p.Profile != served.Profile {
					t.Errorf("%s carries the fingerprint %q and profile %p; want the set's %q and %p", p.Name, p.Digest, p.Profile, served.ProfileDigest, served.Profile)
				}
			}
			if want := []string{"DEEL_TOKEN", "NARROW_READ", "SEALED_READ", "WIDE_READ"}; !reflect.DeepEqual(names, want) {
				t.Fatalf("recordProfiles carries %v; want %v, in the record's order and without PLAIN_KEY", names, want)
			}
		})
	}
}

func TestLegacyProxyGrantReleasesAfterAddingNamedKind(t *testing.T) {
	t.Parallel()
	const (
		legacy = `{"name":"AUTO_TOKEN","proxy":{"hosts":["legacy.example.test"],"headers":["Authorization"],"allow":[{"method":"GET","pathPrefix":"/v1/"}]}}`
		kinds  = `[{"name":"kuberead","hosts":["kube.example.test"],"ways":["swap"],"allow":[{"method":"GET","pathPrefix":"/api/"}]}]`
		named  = `{"name":"KUBE_READ_TOKEN","proxy":"kuberead","requesters":["` + fixtureOperator + `"]}`
	)
	legacyOnly := policytest.ProfilesFile(legacy)
	m, enr, key := newAirlockFixture(t, legacyOnly)
	m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	retag(t, m, policytest.Secret("KUBE_READ_TOKEN", fixtureOperator, policy.TierAgent, "kube-read-v1"))
	onAFakeClock(t, m, legacyOnly)

	release := func(stage, grantID, name, host, value string) string {
		t.Helper()
		out, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
		if err != nil || out.Airlock == nil {
			t.Fatalf("%s: Values(%s) = %+v, %v; want a proxied release of %s", stage, grantID, out, err, name)
		}
		held := out.Airlock.Names[name]
		if held.Value == "" || held.Slots[SlotValue] != held.Value || !reflect.DeepEqual(held.Hosts, []string{host}) {
			t.Fatalf("%s: Values(%s) gave %+v; want %s with a placeholder on %s", stage, grantID, held, name, host)
		}
		holdsNothingOf(t, out, value)
		return held.Value
	}

	before := m.Policy.Get()
	legacyRequest, legacyGrant := grantOf(t, m, enr, key, "read the legacy endpoint", "AUTO_TOKEN")
	digest := before.Secrets["AUTO_TOKEN"].ProfileDigest
	if recorded := recordedDigests(t, m, legacyRequest)["AUTO_TOKEN"]; digest == "" || recorded != digest {
		t.Fatalf("AUTO_TOKEN's recorded digest = %q; want its nonempty served digest %q", recorded, digest)
	}
	legacyPlaceholder := release("before the policy roll", legacyGrant, "AUTO_TOKEN", "legacy.example.test", "auto-v1")
	_, originalVersion, err := m.AirlockValues(t.Context(), legacyGrant)
	if err != nil || originalVersion == "" {
		t.Fatalf("AirlockValues before the roll returned version %q, %v; want the original policy version", originalVersion, err)
	}

	rollProfiles(t, m, policytest.KindsFileOf(kinds, named, legacy))
	after := m.Policy.Get()
	if after.Head.ProfileGeneration <= before.Head.ProfileGeneration || after.Version == before.Version {
		t.Fatalf("the policy roll left the generation or version unchanged: before %d/%s, after %d/%s",
			before.Head.ProfileGeneration, before.Version, after.Head.ProfileGeneration, after.Version)
	}
	if got := after.Secrets["AUTO_TOKEN"].ProfileDigest; got != digest {
		t.Errorf("AUTO_TOKEN's served digest after the roll = %q; want its recorded digest %q", got, digest)
	}
	reloadedLegacyPlaceholder := release("after the policy roll", legacyGrant, "AUTO_TOKEN", "legacy.example.test", "auto-v1")
	if got := reloadedLegacyPlaceholder; got != legacyPlaceholder {
		t.Errorf("the original AUTO_TOKEN grant released a different placeholder after the policy roll: %q, want %q", got, legacyPlaceholder)
	}
	legacyValues, version, err := m.AirlockValues(t.Context(), legacyGrant)
	if err != nil || version == "" || version == originalVersion || legacyValues["AUTO_TOKEN"].Slots[SlotValue] != "auto-v1" {
		t.Fatalf("AirlockValues of the original AUTO_TOKEN grant = %+v under %q, %v; want its stored value under a policy after %q", legacyValues, version, err, originalVersion)
	}

	_, namedGrant := grantOf(t, m, enr, key, "read the kube endpoint", "KUBE_READ_TOKEN")
	placeholder := release("after the policy roll", namedGrant, "KUBE_READ_TOKEN", "kube.example.test", "kube-read-v1")
	values, namedVersion, err := m.AirlockValues(t.Context(), namedGrant)
	if err != nil || namedVersion != version || values["KUBE_READ_TOKEN"].Slots[SlotValue] != "kube-read-v1" {
		t.Fatalf("AirlockValues of the KUBE_READ_TOKEN grant = %+v under %q, %v; want its stored value under the same new policy %q", values, namedVersion, err, version)
	}
	rules := m.AirlockRules()
	if binding := rules.Lookup("KUBE_READ_TOKEN"); binding == nil || binding.Kind != "kuberead" {
		t.Fatalf("the proxy binding for KUBE_READ_TOKEN = %+v; want the declared kind kuberead", binding)
	}
	type decision struct {
		host, method, path string
		allowed            bool
	}
	check := func(name, placeholder, value string, rows []decision) {
		t.Helper()
		grant := proxyrules.Grant{Secret: name, Placeholder: placeholder}
		for _, row := range rows {
			request := &proxyrules.Request{
				ConnectHost: row.host, ConnectPort: 443, SNI: row.host, HostHeader: row.host,
				Method: row.method, Path: row.path, RawPath: row.path,
				Headers: [][2]string{{"Authorization", "Bearer " + placeholder}},
			}
			if ok, why := proxyrules.Decide(rules, grant, value, request); ok != row.allowed {
				t.Errorf("%s decision on %s %s%s = %t (%q); want %t", name, row.method, row.host, row.path, ok, why, row.allowed)
			}
		}
	}
	check("AUTO_TOKEN", reloadedLegacyPlaceholder, legacyValues["AUTO_TOKEN"].Slots[SlotValue], []decision{
		{"legacy.example.test", "GET", "/v1/items", true},
		{"legacy.example.test", "GET", "/api/pods", false},
		{"legacy.example.test", "POST", "/v1/items", false},
	})
	check("KUBE_READ_TOKEN", placeholder, values["KUBE_READ_TOKEN"].Slots[SlotValue], []decision{
		{"kube.example.test", "GET", "/api/pods", true},
		{"kube.example.test", "POST", "/api/pods", false},
		{"legacy.example.test", "GET", "/api/pods", false},
		{"kube.example.test", "GET", "/v1/items", false},
	})
}
