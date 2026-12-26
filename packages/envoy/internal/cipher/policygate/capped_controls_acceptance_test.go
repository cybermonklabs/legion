package policygate

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func TestPolicyGateControlsKeepCappedProfileValid(t *testing.T) {
	in := requestFixture(t, "FIRST_APP")
	const profile = "FIRST_APP_READ"
	secret := in.Set.Secrets[profile]
	secret.MaxGrant = time.Hour
	secret.Requesters = requestOwner
	in.Set.Secrets[profile] = secret
	in.Principals = []policy.Requester{requestPrincipal}

	baseline, err := Run(t.Context(), in, false)
	if err != nil || baseline.ExitCode() != 0 || baseline.ProfileCases["requests/"+profile] == 0 {
		t.Fatalf("baseline did not compare the capped profile: exit %d, cases %v, unknown %v, error %v", baseline.ExitCode(), baseline.ProfileCases, baseline.Unknown, err)
	}
	got, err := Run(t.Context(), in, true)
	if err != nil || got.ExitCode() != 0 {
		t.Fatalf("gate --controls rejected an equivalent capped profile: exit %d, unknown %v, error %v", got.ExitCode(), got.Unknown, err)
	}
	if !slices.ContainsFunc(got.Controls, func(control ControlResult) bool {
		return control.Name == "admit-unseen-outsider" && control.Caught
	}) {
		t.Fatalf("the capped run did not catch the unseen outsider control: %+v", got.Controls)
	}
}
