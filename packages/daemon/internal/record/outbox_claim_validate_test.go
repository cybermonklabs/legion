package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// validateOutboxPayload takes a supervise row that names a claim of its own issue (the claim it
// acts on, SuperviseRequest.Claim), a start's and a close's alike, and refuses one that names a
// claim of another issue: a row of issue A that acted on a claim of issue B would find B's claim, or
// create one whose token names B.
func TestASuperviseClaimIsAClaimOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	own, err := claim.AgentToken("legion", "LEGION-208", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	other, err := claim.AgentToken("legion", "LEGION-999", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	row := func(op SuperviseOp, token claim.Token) SuperviseRequest {
		return SuperviseRequest{Op: op, Tree: "LEGION-208", Role: claim.RoleImplementer, Claim: token, Generation: 1}
	}
	for _, tc := range []struct {
		name string
		row  SuperviseRequest
		ok   bool
	}{
		{name: "a start naming a claim of its own issue", row: row("start", own), ok: true},
		{name: "a start naming a claim of another issue", row: row("start", other)},
		{name: "an issue close naming a claim of its own issue", row: row("issue_close", own), ok: true},
		{name: "a suspend naming a claim of another issue", row: row("suspend", other)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateOutboxPayload("LEGION-208", tc.row)
			if tc.ok && err != nil {
				t.Errorf("validateOutboxPayload of %s = %v, want it taken", tc.name, err)
			}
			if !tc.ok && err == nil {
				t.Errorf("validateOutboxPayload of %s = nil, want it refused", tc.name)
			}
		})
	}
}
