package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// validateOutboxPayload takes a supervise row, of any op, that names a claim of its own issue (the
// claim it acts on, SuperviseRequest.Claim): a start names the claim it runs, and a row of a walk
// over every claim of an issue names each stored claim it reaches (workflow's claimTargets,
// everyClaim, and the daemon's claimsOfIssue walks), each of them a claim of that issue. It refuses
// a row that names a claim of another issue, whose token names an issue the row does not act on.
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
		{name: "a non-start naming a claim of its own issue", issue: "LEGION-208", row: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Claim: own, Generation: 1}, ok: true},
		{name: "a non-start naming a claim of another issue", issue: "LEGION-208", row: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Claim: other, Generation: 1}},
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
