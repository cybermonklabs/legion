package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C3 of the notice core's planted faults: a provider-errors notice told while no controller is
// registered is queued all the same, and the notice core, which reads that no controller holds the
// project, writes it into the project's outage item. Admission decides no routing of its own: a
// notice it did not queue reached nobody.
func TestAControllerNoticeWithNoControllerRegisteredIsQueuedForTheNoticeCore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	tellOfProviderErrors(t, pool, admission, "LEGION-208", claim.RoleImplementer)
	assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-208", payload: record.ControllerNotice{
		Kind: record.ProviderErrorsNotice, Role: claim.RoleImplementer, Reason: "6 turns in a row ended in a provider error"}}})
}
