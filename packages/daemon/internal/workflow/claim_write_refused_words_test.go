package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestARefusedClaimWriteNamesTheControllerAndNoToolToItsArchitect(t *testing.T) {
	fact := intake.ClaimWriteRefused{Issue: "LEGION-2", Role: claim.RoleImplementer, Generation: 3, Store: "PutClaim"}
	told := claimWriteRefusedReason("LEGION-2", fact, true)
	if !strings.Contains(told, "send the claim and this notice to the project's controller, whose role topic is `notifications.role.legion-legion-controller`. ") ||
		strings.Contains(told, "legion tool") || strings.Contains(told, "envoy session send") || strings.Contains(told, "envoy topic publish") {
		t.Errorf("the architect is told %q, want the controller's topic and no tool or command", told)
	}
	if none := claimWriteRefusedReason("LEGION-2", fact, false); strings.Contains(none, "controller") {
		t.Errorf("a notice that addresses no architect says %q", none)
	}
}
