package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// releaseStoppedPodRole restores an ended claim with the project release's durable mark.
func (h *harness) releaseStoppedPodRole(role claim.Role) *podRole {
	h.t.Helper()
	return h.podRoleOf(h.ctx, role, StateQueued, true, true)
}

// The boot's starts of the claims a project release stopped go as the starts no request raised do
// in TestThePodsStartsGoInTheDesignsOrder (podstart_test.go): of the starts that wait behind the
// pod's holder, the role working the issue's phase goes first, then the others in the order of
// claim.Roles.
func TestTheBootsStartsOfTheClaimsAProjectReleaseStoppedGoAsNoRequestRaisedThem(t *testing.T) {
	// Post the boot's normal starts in an order that puts the phase worker last, while a start
	// the operator requested holds the pod.
	h := podHarness(t, claim.RoleImplementer)
	holder := h.endedPodRole(claim.RolePlanner)
	reviewer := h.releaseStoppedPodRole(claim.RoleReviewer)
	tester := h.releaseStoppedPodRole(claim.RoleTester)
	implementer := h.releaseStoppedPodRole(claim.RoleImplementer)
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
