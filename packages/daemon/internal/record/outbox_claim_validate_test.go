package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// validateOutboxPayload takes a supervise start that names a claim of its own issue (the claim it
// acts on and runs, SuperviseRequest.Claim), and refuses a start that names a claim of another
// issue and any row of another op that names a claim: a start acts on its claim, and a row of
// another op that named one would act on a claim its producer does not hold, or a start of issue A
// on a claim of issue B would find B's claim or create one whose token names B.
func TestASuperviseClaimIsAStartOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	own, err := claim.AgentToken("legion", "LEGION-208", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	other, err := claim.AgentToken("legion", "LEGION-999", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	start := func(issue string, token claim.Token) SuperviseRequest {
		return SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Claim: token, Generation: 1}
	}
	for _, tc := range []struct {
		name  string
		issue string
		row   SuperviseRequest
		ok    bool
	}{
		{name: "a start naming a claim of its own issue", issue: "LEGION-208", row: start("LEGION-208", own), ok: true},
		{name: "a start naming a claim of another issue", issue: "LEGION-208", row: start("LEGION-208", other)},
		{name: "a non-start naming a claim", issue: "LEGION-208", row: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Claim: own, Generation: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateOutboxPayload(tc.issue, tc.row)
			if tc.ok && err != nil {
				t.Errorf("validateOutboxPayload of %s = %v, want it taken", tc.name, err)
			}
			if !tc.ok && err == nil {
				t.Errorf("validateOutboxPayload of %s = nil, want it refused", tc.name)
			}
		})
	}
}
