package supervise

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func (h *harness) podRoleReleaseStopped(role claim.Role) *podRole {
	h.t.Helper()
	return h.podRoleOf(h.ctx, role, StateQueued, true, true)
}

func TestTheBootsStartsOfTheClaimsAProjectReleaseStoppedGoAsNoRequestRaisedThem(t *testing.T) {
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
