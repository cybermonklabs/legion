package requests

import (
	"maps"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
)

// The kinds the variables rows put names behind, each on a host of its own: utest, which declares
// two variables; uone, which declares one; novars, which declares none; and aws as policytest.Kinds
// declares it, whose way signs a stored key pair again and which declares no variable either.
var (
	utestKind  = proxyrules.Kind{Name: "utest", Hosts: []string{"api.utest.example"}, Ways: []string{proxyrules.WaySwap}, Variables: []string{"U_TOKEN", "U_KEY"}}
	uoneKind   = proxyrules.Kind{Name: "uone", Hosts: []string{"api.uone.example"}, Ways: []string{proxyrules.WaySwap}, Variables: []string{"U_ONE"}}
	novarsKind = proxyrules.Kind{Name: "novars", Hosts: []string{"api.novars.example"}, Ways: []string{proxyrules.WaySwap}}
	awsKind    = proxyrules.Kind{Name: "aws", Hosts: []string{"*.amazonaws.com"}, Ways: []string{proxyrules.WaySign}}
)

// TestTheReleaseNamesEachPlaceholdersVariables: a release names, for each name it holds back, the
// variables the name's kind declares, which is where the client puts the name's placeholder. A
// name behind a kind of two variables is answered both, in the kind's order, and a name behind a
// kind of none is answered an empty list that is not nil, which the wire writes as [] rather than
// leaving the member out as a broker from before it does.
func TestTheReleaseNamesEachPlaceholdersVariables(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, proxyrules.Rules{
		Kinds: []proxyrules.Kind{utestKind, novarsKind},
		Names: []proxyrules.Binding{rule("UTEST_TOKEN", "utest"), rule("NOVARS_TOKEN", "novars")},
	})
	retag(t, m,
		policytest.Secret("UTEST_TOKEN", fixtureOperator, policy.TierAgent, "utest-v1"),
		policytest.Secret("NOVARS_TOKEN", fixtureOperator, policy.TierAgent, "novars-v1"),
	)
	_, grantID := grantOf(t, m, enr, key, "read both", "UTEST_TOKEN", "NOVARS_TOKEN")

	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values = %+v, %v; want both names behind the proxy", release, err)
	}
	if got, want := release.Airlock.Names["UTEST_TOKEN"].Variables, utestKind.Variables; !slices.Equal(got, want) {
		t.Errorf("UTEST_TOKEN's variables = %#v; want its kind's %#v, in the kind's order", got, want)
	}
	if got := release.Airlock.Names["NOVARS_TOKEN"].Variables; got == nil || len(got) != 0 {
		t.Errorf("NOVARS_TOKEN's variables = %#v; want an empty list that is not nil, which the wire writes as []", got)
	}
	holdsNothingOf(t, release, "utest-v1")
	holdsNothingOf(t, release, "novars-v1")
}

// TestTheReleaseNamesEveryHeldBackNamesVariables is the inventory of that rule: one grant of
// names behind each shape of kind a release meets - a kind of two variables, one of one, one of
// none, and aws, whose name is a stored key pair the proxy signs a call with - beside a name
// behind no kind, every one of them releasable. No name is under an inline binding: that is a dpop
// capability, which a release refuses (ErrMintedOnly), and whose capabilities only the two OAuth
// writers answer (internal/cipher/oauth, whose tests hold their entries to no variables). The
// names the airlock holds back are listed from the test policy and the grant rather than by hand,
// and the release's airlock names exactly those, each with its own kind's variables and an empty
// list that is not nil for a kind of none.
func TestTheReleaseNamesEveryHeldBackNamesVariables(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, proxyrules.Rules{
		Kinds: []proxyrules.Kind{utestKind, uoneKind, novarsKind, awsKind},
		Names: []proxyrules.Binding{rule("UTEST_TOKEN", "utest"), rule("UONE_TOKEN", "uone"), rule("NOVARS_TOKEN", "novars"), rule("AWS_KEY", "aws")},
	})
	retag(t, m,
		policytest.Secret("UTEST_TOKEN", fixtureOperator, policy.TierAgent, "utest-v1"),
		policytest.Secret("UONE_TOKEN", fixtureOperator, policy.TierAgent, "uone-v1"),
		policytest.Secret("NOVARS_TOKEN", fixtureOperator, policy.TierAgent, "novars-v1"),
		policytest.Secret("AWS_KEY", fixtureOperator, policy.TierAgent, `{"access_key_id":"AKIAONE","secret_access_key":"two"}`),
		policytest.Secret("SECOND_TOKEN", fixtureOperator, policy.TierAgent, "second-v1"),
	)
	granted := []string{"UTEST_TOKEN", "UONE_TOKEN", "NOVARS_TOKEN", "AWS_KEY", "SECOND_TOKEN"}
	_, grantID := grantOf(t, m, enr, key, "read them all", granted...)

	// The inventory: each granted name the policy binds, with the variables of the kind it is
	// bound to, copied so an empty list is one that is not nil.
	rules := m.AirlockRules()
	want := map[string][]string{}
	for _, name := range granted {
		binding := rules.Lookup(name)
		if binding == nil {
			continue
		}
		kind := rules.KindOf(binding)
		if kind == nil {
			t.Fatalf("the policy binds %s to the kind %q, which it does not declare", name, binding.Kind)
		}
		want[name] = append([]string{}, kind.Variables...)
	}
	if got := slices.Sorted(maps.Keys(want)); !slices.Equal(got, []string{"AWS_KEY", "NOVARS_TOKEN", "UONE_TOKEN", "UTEST_TOKEN"}) {
		t.Fatalf("UNKNOWN: the policy holds back %v of the grant; want the four names behind a kind, so the inventory meets each shape", got)
	}

	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values = %+v, %v; want the names behind a kind held back", release, err)
	}
	if got := release.Values; len(got) != 1 || got["SECOND_TOKEN"] != "second-v1" {
		t.Errorf("values = %v; want SECOND_TOKEN's alone, the one name behind no kind", got)
	}
	if got, held := slices.Sorted(maps.Keys(release.Airlock.Names)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, held) {
		t.Fatalf("the airlock names %v; want exactly the names the policy holds back, %v", got, held)
	}
	for name, variables := range want {
		if got := release.Airlock.Names[name].Variables; got == nil || !slices.Equal(got, variables) {
			t.Errorf("%s's variables = %#v; want its own kind's %#v, an empty list that is not nil for a kind of none", name, got, variables)
		}
	}
}
