package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A pause's stop row names the claim it stops where that claim is not its role's own token
// (pause.StopRow, record.SuperviseClaimNamed): the agent of key a, `…-implementer`, holding the
// tester's role, is named, and the executor stops it (record.SuperviseRequest.ClaimOf). The
// tester's own claim is not named, and its row carries no `claim` key, so with no plan that names a
// key a release before this one reads every stop row.
func TestAPauseStopRowNamesAClaimThatIsNotItsRolesOwn(t *testing.T) {
	t.Parallel()
	held := store.Pause{ID: 7, Project: "LEGION", Reason: "the model provider is down"}
	for _, tc := range []struct {
		name  string
		agent claim.Role
		named bool
	}{
		{name: "a keyed agent holding the tester's role", agent: claim.RoleImplementer, named: true},
		{name: "the tester's own claim", agent: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := mustClaimToken(t, pauseIssue, tc.agent)
			row, err := pause.StopRow(held, store.PauseStopClaim{Claim: token, Tree: pauseIssue, Issue: pauseIssue, Role: claim.RoleTester, Generation: 1})
			if err != nil {
				t.Fatalf("the stop row of %s: %v", token, err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &keys); err != nil {
				t.Fatalf("decode the stop row of %s: %v", token, err)
			}
			if _, has := keys["claim"]; has != tc.named {
				t.Fatalf("the stop row of %s carries a claim key %t, want %t: %s", token, has, tc.named, row.Payload)
			}
			var request record.SuperviseRequest
			if err := json.Unmarshal(row.Payload, &request); err != nil {
				t.Fatalf("decode the stop row of %s: %v", token, err)
			}
			if reads, err := request.ClaimOf("legion", pauseIssue); err != nil || reads != token {
				t.Fatalf("the stop row of %s reads back as %s (%v), want the claim it stops", token, reads, err)
			}
		})
	}
}
