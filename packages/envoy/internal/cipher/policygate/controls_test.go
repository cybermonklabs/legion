package policygate

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func TestPolicyGateEachControlProducesADifference(t *testing.T) {
	in, err := fixtureControlInputs(t.Context(), Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	in.Principals = []policy.Requester{{Person: true, Operator: controlPerson, Holder: "person:" + controlPerson}}
	got, err := Run(t.Context(), in, true)
	if err != nil {
		t.Fatal(err)
	}
	requirePolicyGateControls(t, got, false)
	if owner := got.Owners["POLICY_GATE_CONTROL_APP"]; owner.Owner != controlPerson || owner.Source != "tag" {
		t.Fatalf("control App owner = %+v, want %s from the tag", owner, controlPerson)
	}
}

func TestPolicyGateControlsUseFallbackWhenNoApps(t *testing.T) {
	in := Inputs{Inputs: cedarconvert.Inputs{Set: policy.NewSet(nil)}}
	got, err := Run(t.Context(), in, true)
	if err != nil {
		t.Fatal(err)
	}
	requirePolicyGateControls(t, got, true)
}

func requirePolicyGateControls(t *testing.T, got Report, requireFallback bool) {
	t.Helper()
	if len(got.Unknown) != 0 || len(got.Differences) != 0 || got.ExitCode() != 0 {
		t.Fatalf("unmodified gate: exit %d, unknown %v, differences %v, controls %+v", got.ExitCode(), got.Unknown, got.Differences, got.Controls)
	}
	var names []string
	for _, control := range got.Controls {
		names = append(names, control.Name)
		if !control.Caught || len(control.Differences) == 0 {
			t.Errorf("control %q did not change any comparison: %+v", control.Name, control)
		}
		if requireFallback && !control.Fixture {
			t.Errorf("control %q did not use the fallback fixture: %+v", control.Name, control)
		}
	}
	want := []string{"widen-repository", "raise-permission", "widen-principal-reach", "change-requester", "admit-unseen-outsider"}
	if !slices.Equal(names, want) {
		t.Fatalf("controls = %v, want %v", names, want)
	}
}
