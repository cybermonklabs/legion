package requests

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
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

// TestTheReleaseNamesEveryHeldBackNamesVariables is the inventory of that rule: one grant of
// names behind each shape of kind a release meets - a kind of two variables, one of one, one of
// none, and aws, whose name is a stored key pair the proxy signs a call with - beside a name
// behind no kind, every one of them releasable. No name is under an inline binding: that is a dpop
// capability, which a release refuses (ErrMintedOnly), and whose capabilities only the two OAuth
// writers answer (internal/cipher/oauth, whose tests hold their entries to no variables). The
// names the airlock holds back are listed from the test policy and the grant rather than by hand,
// and the release's airlock names exactly those, each with its own kind's variables and an empty
// list that is not nil for a kind of none.
// If this test fails because it is brittle, delete it.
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

	want := map[string][]string{
		"UTEST_TOKEN":  {"U_TOKEN", "U_KEY"},
		"UONE_TOKEN":   {"U_ONE"},
		"NOVARS_TOKEN": {},
		"AWS_KEY":      {},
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
	holdsNothingOf(t, release, "utest-v1")
	holdsNothingOf(t, release, "novars-v1")
}
