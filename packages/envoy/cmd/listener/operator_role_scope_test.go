package main

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAnOperatorClaimNeedsItsOwnProjectCredential(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"ALPHA", "BETA"})
	onStillClock(rig.deps, rig.harness.sessionClock)
	const own = "ses_operator_alpha"
	const foreign = "ses_operator_beta"
	ownToken := rig.personToken(own, "ALPHA")
	foreignToken := rig.personToken(foreign, "BETA")
	requireStatus(t, rig.subscribe(t, ownToken, own), http.StatusOK, "ALPHA's session registration")
	requireStatus(t, rig.subscribe(t, foreignToken, foreign), http.StatusOK, "BETA's session registration")
	role := contracts.OperatorRoleToken("alpha")
	for _, name := range []string{role, "ALPHA." + role} {
		answer := rig.call(t, http.MethodPost, foreignToken, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, foreign, name))
		requireEdgeRefusal(t, answer, http.StatusForbidden, "role_not_in_project", "BETA-only claim of "+name)
	}
	answer := rig.call(t, http.MethodPost, ownToken, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, own, role))
	requireStatus(t, answer, http.StatusOK, "ALPHA's claim of its operator role")
	requireRoleHolder(t, rig, ownToken, role, own)
}
