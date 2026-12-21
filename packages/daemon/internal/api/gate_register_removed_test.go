package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTheRemovedGateRegistrationRouteCannotAct(t *testing.T) {
	const issue, artifact = "LEGION-208", "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"
	h, facts, statuses := newArchitectHarness(t, nil, nil)
	statuses.documents = map[string]string{artifact: issue}
	statuses.approvals = map[string]dispatch.Approval{artifact: {State: "none", LatestVersion: 7}}
	seedTree(t, h, issue)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	valid := map[string]any{"grantId": architect.grant(t), "issue": issue, "artifactId": artifact, "version": 7}

	for _, tc := range []struct {
		name string
		body any
	}{
		{name: "valid legacy registration", body: valid},
		{name: "no body"},
		{name: "malformed body", body: `{"grantId":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := h.requestUnsettled(http.MethodPost, "/legion/v1/gates/register", tc.body, nil)
			message := refused(t, response, http.StatusGone, "ROUTE_REMOVED")
			if !strings.Contains(message, "/legion/v1/handoff/complete") || !strings.Contains(message, "designComplete") {
				t.Errorf("refusal does not tell the caller how to report design completion: %q", message)
			}
		})
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Errorf("the removed route applied facts: %#v", got)
	}
}
