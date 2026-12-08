package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// validateOutboxPayload refuses a supervise row whose named claim is of an issue other than the one
// it acts on (SuperviseRequest.ClaimIssue), a start's, a close's and a pause's stop alike, for a row
// keyed by its claim's issue and a project-keyed pause_stop whose payload names the issue.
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
