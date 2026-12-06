package pods

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// StartSlot resolves a start's slot by its claim once, for every reader (the record's
// record.Store.StartsWaitingForPodSince, the idle view and the outbox): an omitted claim keeps the
// role's own slot (claim.Agent of the role), an explicit claim resolves to the agent its token
// names (claim.Token.Slot), and a claim that names no slot is a malformed claim, which is an error
// and is never taken as the role's own. The row decoder refuses such a claim at enqueue
// (validateOutboxPayload), so a persisted row's claim always resolves. The control is StartSlot
// reading a malformed claim as none, which would run a second agent's start in the role's own slot.
func TestStartSlotResolvesAStartsSlotByItsClaim(t *testing.T) {
	t.Parallel()
	if slot, err := StartSlot(claim.RoleImplementer, ""); err != nil || slot != claim.Agent(claim.RoleImplementer) {
		t.Errorf("StartSlot of a start that names no claim = %q, %v; want the role's own slot %q", slot, err, claim.RoleImplementer)
	}
	named, err := claim.AgentToken("legion", "LEGION-1", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	if slot, err := StartSlot(claim.RoleImplementer, named); err != nil || slot != "implementer-2" {
		t.Errorf("StartSlot of a start naming %s = %q, %v; want the claim's own slot implementer-2", named, slot, err)
	}
	if slot, err := StartSlot(claim.RoleImplementer, "not-a-claim-token"); err == nil {
		t.Errorf("StartSlot of a start naming a malformed claim = %q, nil; want an error, never the role's own slot", slot)
	}
}
