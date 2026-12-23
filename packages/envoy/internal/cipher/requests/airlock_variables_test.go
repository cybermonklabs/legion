package requests

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// The kinds declare two variables, one variable, or none. AWS uses signing
// instead of swapping a value and also declares no variables.
var (
	utestKind  = proxyrules.Kind{Name: "utest", Hosts: []string{"api.utest.example"}, Ways: []string{proxyrules.WaySwap}, Variables: []string{"U_TOKEN", "U_KEY"}}
	uoneKind   = proxyrules.Kind{Name: "uone", Hosts: []string{"api.uone.example"}, Ways: []string{proxyrules.WaySwap}, Variables: []string{"U_ONE"}}
	novarsKind = proxyrules.Kind{Name: "novars", Hosts: []string{"api.novars.example"}, Ways: []string{proxyrules.WaySwap}}
	awsKind    = proxyrules.Kind{Name: "aws", Hosts: []string{"*.amazonaws.com"}, Ways: []string{proxyrules.WaySign}}
)

// A release gives each protected name its own variable list. A kind with no
// variables has an empty list, not a nil list.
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
		"AWS_KEY":      {},
		"NOVARS_TOKEN": {},
		"UONE_TOKEN":   {"U_ONE"},
		"UTEST_TOKEN":  {"U_TOKEN", "U_KEY"},
	}

	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values = %+v, %v; want the names behind a kind held back", release, err)
	}
	if got := release.Values; len(got) != 1 || got["SECOND_TOKEN"] != "second-v1" {
		t.Errorf("values = %v; want SECOND_TOKEN's alone, the one name behind no kind", got)
	}
	if got, held := slices.Sorted(maps.Keys(release.Airlock.Names)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, held) {
		t.Fatalf("the airlock names %v; want %v", got, held)
	}
	for name, variables := range want {
		if got := release.Airlock.Names[name].Variables; got == nil || !slices.Equal(got, variables) {
			t.Errorf("%s's variables = %#v; want %#v, non-nil for a kind with no variables", name, got, variables)
		}
	}
	for _, protected := range []string{"utest-v1", "uone-v1", "novars-v1"} {
		holdsNothingOf(t, release, protected)
	}
}
