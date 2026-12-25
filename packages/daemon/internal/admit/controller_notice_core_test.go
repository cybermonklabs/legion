package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A provider-errors report is queued once even without a registered controller. Its delivery
// belongs to the notice core: an admission decision to drop the row would lose that report.
func TestAControllerNoticeWithNoControllerRegisteredIsQueuedForTheNoticeCore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	tellOfProviderErrors(t, pool, admission, "LEGION-208", claim.RoleImplementer)
	assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-208", payload: record.ControllerNotice{
		Kind: record.ProviderErrorsNotice, Role: claim.RoleImplementer, Reason: "6 turns in a row ended in a provider error"}}})
}
