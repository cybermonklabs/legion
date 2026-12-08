package textcheck

import "testing"

// The rollback must replace released suspension values before the earlier daemon
// starts. Keeping the widened check and version row does not remove that step.
func TestRollbackOrderListIncludesReleasedClaimSuspensions(t *testing.T) {
	requireDocumentedRollbackEntry(t, "20261101201850_claim_suspended_by_released",
		"docs/kubernetes.md#rolling-back-idle-release")
}
