package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func (h *harness) podRoleSuspendedBy(role claim.Role, by SuspendSource) *podRole {
	h.t.Helper()
	return h.podRoleOf(h.ctx, role, StateSuspended, by)
}

// The boot's starts of the claims a project release stopped go as the starts no request raised do
// in TestThePodsStartsGoInTheDesignsOrder (podstart_test.go): of the starts that wait behind the
// pod's holder, the role working the issue's phase goes first, then the others in the order of
// claim.Roles.
func TestTheBootsStartsOfTheClaimsAProjectReleaseStoppedGoAsNoRequestRaisedThem(t *testing.T) {
	h := podHarness(t, claim.RoleImplementer)
	holder := h.podRole(claim.RolePlanner, StateSuspended)
	reviewer := h.podRoleSuspendedBy(claim.RoleReviewer, SuspendedByProjectRelease)
	tester := h.podRoleSuspendedBy(claim.RoleTester, SuspendedByProjectRelease)
	implementer := h.podRoleSuspendedBy(claim.RoleImplementer, SuspendedByProjectRelease)
	h.mustPostTo(holder.m, RequestResume{Claim: holder.token, By: SuspendedByOperator})
	bootStart := func(r *podRole) <-chan error {
		return h.postAsync(r.m, RequestRuleResume{Claim: r.token, Reason: "the boot starts a claim the project release stopped"})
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
