package policygate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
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
	if owner := got.Owners["POLICY_GATE_CONTROL_APP"]; owner.Owner != "group:policy-gate@example.invalid" || owner.Source != "table" {
		t.Fatalf("control App did not use its table owner: %+v", owner)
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

func TestPolicyGateFailsIfConversionIgnoresOwnerTableFaults(t *testing.T) {
	in, err := fixtureControlInputs(t.Context(), Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	in.Principals = []policy.Requester{{Person: true, Operator: controlPerson, Holder: "person:" + controlPerson}}
	in.Convert = func(change cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change.Owners = in.Owners
		return cedarconvert.Convert(change)
	}
	report, err := Run(t.Context(), in, true)
	if err != nil || report.ExitCode() != 1 || len(report.OwnerControls) != 2 ||
		slices.ContainsFunc(report.OwnerControls, func(c OwnerControlResult) bool { return c.Caught }) {
		t.Fatalf("broken converter escaped owner table controls: exit %d, report %+v, err %v", report.ExitCode(), report.OwnerControls, err)
	}
}

func requirePolicyGateControls(t *testing.T, got Report, requireFallback bool) {
	t.Helper()
	summary, err := got.Summary()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"POLICY_GATE_CONTROL_APP: missing from the owner table", "POLICY_GATE_CONTROL_APP: shared is not an owner"} {
		if !strings.Contains(string(summary), want) {
			t.Errorf("owner table fault did not report %q", want)
		}
	}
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
		switch control.Name {
		case "widen-repository":
			if !slices.ContainsFunc(control.Differences, func(d Difference) bool { return d.Case.Operation != "" }) {
				t.Errorf("repository fault did not change any App operation")
			}
		case "automatic-to-owner-approval":
			if !slices.ContainsFunc(control.Differences, func(d Difference) bool {
				return d.Gate == "decisions" && d.Case.Operation == string(policy.ActionUse) &&
					strings.HasPrefix(d.Before, "automatic ") && strings.Contains(d.After, " by group:policy-gate@example.invalid")
			}) {
				t.Errorf("approver exemption hid the change from automatic use to approval")
			}
		}
	}
	want := []string{"widen-repository", "raise-permission", "widen-principal-reach", "change-requester", "admit-unseen-outsider", "automatic-to-owner-approval"}
	if !slices.Equal(names, want) {
		t.Fatalf("controls = %v, want %v", names, want)
	}
}
