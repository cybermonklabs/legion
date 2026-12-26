package policygate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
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

func TestPolicyGateOutsiderControlsDependOnPolicyCensus(t *testing.T) {
	ctx := t.Context()
	in, err := fixtureControlInputs(ctx, Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	in.Convert = cedarconvert.Convert
	change, err := in.Convert(in.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := cedarpolicy.NewSnapshot(in.Revision, change.Put)
	if err != nil {
		t.Fatal(err)
	}

	broken, err := Run(ctx, in, false)
	if err != nil || broken.ExitCode() != 0 {
		t.Fatalf("unmodified gate: exit %d, err %v", broken.ExitCode(), err)
	}
	principals := gatePrincipals(ctx, in, change.Put, &broken)
	if err := runControlsWithCensus(ctx, in, change.Put, snapshot, principals, &broken,
		func(policyrev.Rows) []policyPrincipal { return nil }); err != nil {
		t.Fatal(err)
	}
	if broken.ExitCode() != 1 {
		t.Fatalf("gate with disabled census: exit %d, want 1; controls %+v", broken.ExitCode(), broken.Controls)
	}

	working, err := Run(ctx, in, true)
	if err != nil || working.ExitCode() != 0 {
		t.Fatalf("gate with working census: exit %d, err %v; controls %+v", working.ExitCode(), err, working.Controls)
	}
	for _, name := range []string{"admit-unseen-outsider"} {
		brokenIndex := slices.IndexFunc(broken.Controls, func(c ControlResult) bool { return c.Name == name })
		workingIndex := slices.IndexFunc(working.Controls, func(c ControlResult) bool { return c.Name == name })
		if brokenIndex < 0 || workingIndex < 0 {
			t.Fatalf("control %q missing: disabled %+v, working %+v", name, broken.Controls, working.Controls)
		}
		if got := broken.Controls[brokenIndex]; got.Caught || len(got.Differences) != 0 {
			t.Errorf("control %q caught a change with the census disabled: %+v", name, got)
		}
		if got := working.Controls[workingIndex]; !got.Caught || !slices.ContainsFunc(got.Differences, func(d Difference) bool {
			return d.Case.Principal == "person:policy-gate-control-outsider@example.invalid"
		}) {
			t.Errorf("control %q did not report the newly discovered person: %+v", name, got)
		}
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

func TestPolicyGateAddsControlWitnessToDeploymentConversion(t *testing.T) {
	in, err := fixtureControlInputs(t.Context(), Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	const deployed = "POLICY_GATE_CONTROL_APP"
	// This deployment's binding has no repository clause for the control to widen.
	in.Legacy.Repositories = nil
	in.Principals = []policy.Requester{{Person: true, Operator: controlPerson, Holder: "person:" + controlPerson}}
	var augmented bool
	in.Convert = func(change cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		if len(change.Sources) > 1 {
			augmented = true
			original := change.Sources[deployed]
			if original.Name != deployed || change.Set.Secrets[deployed].Profile == nil || change.Owners[deployed] != in.Owners[deployed] ||
				change.Legacy.AppOperations["dispatch"] != in.Legacy.AppOperations["dispatch"] {
				t.Fatalf("control replaced deployment inputs: %+v", change.Sources)
			}
		}
		return cedarconvert.Convert(change)
	}
	report, err := Run(t.Context(), in, true)
	if err != nil || report.ExitCode() != 0 || !augmented || len(in.Sources) != 1 || len(in.Legacy.Repositories) != 0 {
		t.Fatalf("control did not preserve and extend the deployment conversion: exit %d, controls %+v, augmented %t, err %v", report.ExitCode(), report.Controls, augmented, err)
	}
}

func TestPolicyGateWitnessDoesNotReplaceOccupiedBindings(t *testing.T) {
	bindings := map[string]config.AppOperationBinding{
		"dispatch":       {Source: "UNSERVED_DISPATCH", AppID: "111"},
		"legion-daemond": {Source: "UNSERVED_DAEMON", AppID: "222"},
	}
	out, _, account, err := addControlWitness(t.Context(), Inputs{Inputs: cedarconvert.Inputs{
		Set: policy.NewSet(nil), Legacy: config.LegacyGitHubInputs{AppOperations: bindings},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if account != "" || out.Legacy.AppOperations["dispatch"] != bindings["dispatch"] ||
		out.Legacy.AppOperations["legion-daemond"] != bindings["legion-daemond"] {
		t.Fatalf("witness replaced an occupied deployment binding: %v", out.Legacy.AppOperations)
	}
}

func TestPolicyGateFailsIfConversionIgnoresOwnerTableFaults(t *testing.T) {
	in, err := fixtureControlInputs(t.Context(), Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	in.Principals = []policy.Requester{{Person: true, Operator: controlPerson, Holder: "person:" + controlPerson}}
	in.Convert = func(change cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		if len(change.Sources) == len(in.Sources) {
			change.Owners = in.Owners
		}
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
	wantExit := 0
	if requireFallback {
		wantExit = 3
		if !slices.Contains(got.Unknown, "GitHub profiles and access words") {
			t.Fatalf("control fixture hid the empty production population: %+v", got.Unknown)
		}
	}
	if len(got.Differences) != 0 || got.ExitCode() != wantExit {
		t.Fatalf("unmodified gate: exit %d, unknown %v, differences %v, controls %+v", got.ExitCode(), got.Unknown, got.Differences, got.Controls)
	}
	var names []string
	for _, control := range got.Controls {
		names = append(names, control.Name)
		if !control.Caught || len(control.Differences) == 0 && len(control.Unknown) == 0 {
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
			if !slices.ContainsFunc(control.Differences, func(d Difference) bool {
				return d.Gate == "decisions" && strings.HasPrefix(d.Before, "person by anyone ") &&
					strings.Contains(d.After, " by policy-gate-control-outsider") &&
					strings.Contains(d.Expected, " by group:policy-gate@example.invalid")
			}) {
				t.Errorf("approver exemption did not check routing to a wrong owner")
			}
		}
	}
	want := []string{"widen-repository", "widen-account", "use-target", "change-requester", "admit-unseen-outsider", "automatic-to-owner-approval", "skip-pre-conversion-evaluation", "omit-request-profile", "change-installation", "change-mint-permission", "refuse-readable-pair"}
	if !slices.Equal(names, want) {
		t.Fatalf("controls = %v, want %v", names, want)
	}
}
