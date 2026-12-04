package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// validateOutboxPayload takes a supervise row that names a claim of the issue it acts on (the
// claim SuperviseRequest.Claim, on SuperviseRequest.ClaimIssue: its payload's Issue on a pause_stop
// row keyed by the project, else the row's own key), a start's, a close's and a pause's stop alike,
// and refuses one that names a claim of another issue: a row of issue A that acted on a claim of
// issue B would find B's claim, or create one whose token names B.
func TestASuperviseClaimIsAClaimOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	tok := func(issue, agent string) claim.Token {
		t.Helper()
		token, err := claim.AgentToken("legion", issue, claim.Agent(agent))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	row := func(op SuperviseOp, token claim.Token) SuperviseRequest {
		return SuperviseRequest{Op: op, Tree: "LEGION-208", Role: claim.RoleImplementer, Claim: token, Generation: 1}
	}
	pauseStop := func(issue string, token claim.Token) SuperviseRequest {
		return SuperviseRequest{Op: "pause_stop", Role: claim.RoleImplementer, Claim: token, Issue: issue, Pause: 1}
	}
	for _, tc := range []struct {
		name string
		key  string
		row  SuperviseRequest
		ok   bool
	}{
		{name: "a start naming a claim of its own issue", key: "LEGION-208", row: row("start", tok("LEGION-208", "implementer-2")), ok: true},
		{name: "a start naming a claim of another issue", key: "LEGION-208", row: row("start", tok("LEGION-999", "implementer-2"))},
		{name: "an issue close naming a claim of its own issue", key: "LEGION-208", row: row("issue_close", tok("LEGION-208", "implementer-2")), ok: true},
		{name: "a suspend naming a claim of another issue", key: "LEGION-208", row: row("suspend", tok("LEGION-999", "implementer-2"))},
		// A pause_stop of a claim of another project's issue is keyed by the project (pause.StopKey)
		// and names that issue in its payload, so the claim is read on INFRA-5, not the key LEGION.
		{name: "a project-keyed pause_stop naming a claim of its payload's issue", key: "LEGION", row: pauseStop("INFRA-5", tok("INFRA-5", "implementer-2")), ok: true},
		{name: "a project-keyed pause_stop naming a claim of another issue", key: "LEGION", row: pauseStop("INFRA-5", tok("INFRA-6", "implementer-2"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateOutboxPayload(tc.key, tc.row)
			if tc.ok && err != nil {
				t.Errorf("validateOutboxPayload of %s = %v, want it taken", tc.name, err)
			}
			if !tc.ok && err == nil {
				t.Errorf("validateOutboxPayload of %s = nil, want it refused", tc.name)
			}
		})
	}
}
