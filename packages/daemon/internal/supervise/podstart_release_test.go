package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func (h *harness) podRoleReleaseStopped(role claim.Role) *podRole {
	h.t.Helper()
	return h.podRoleOf(h.ctx, role, StateQueued, true, true)
}

// The boot's starts of the claims a project release stopped go as the starts no request raised do
// in TestThePodsStartsGoInTheDesignsOrder (podstart_test.go): of the starts that wait behind the
// pod's holder, the role working the issue's phase goes first, then the others in the order of
// claim.Roles.
func TestTheBootsStartsOfTheClaimsAProjectReleaseStoppedGoAsNoRequestRaisedThem(t *testing.T) {
	// The implementer works the phase. The daemon's next boot resumes by rule each claim the
	// project release stopped (workflow's startReleaseStopped), here in an order that puts the
	// phase worker last, while an operator's resume of the planner holds the pod.
	h := podHarness(t, claim.RoleImplementer)
	holder := h.endedPodRole(claim.RolePlanner)
	reviewer := h.podRoleReleaseStopped(claim.RoleReviewer)
	tester := h.podRoleReleaseStopped(claim.RoleTester)
	implementer := h.podRoleReleaseStopped(claim.RoleImplementer)
	h.mustPostTo(holder.m, RequestSpawn{Claim: holder.token, Exempt: true})
	bootStart := func(r *podRole) <-chan error {
		return h.postAsync(r.m, RequestSpawn{Claim: r.token})
	}

	reviewerStarted := bootStart(reviewer)
	h.wantWaitsForPod(reviewer, 0)
	testerStarted := bootStart(tester)
	h.wantWaitsForPod(tester, 0)
	implementerStarted := bootStart(implementer)
	h.wantWaitsForPod(implementer, 0)

	h.wantStartOrder(holder, waitingStart{implementer, implementerStarted}, waitingStart{tester, testerStarted},
		waitingStart{reviewer, reviewerStarted})
}
