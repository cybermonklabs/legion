package textcheck

import "testing"

// The release's rollback deletes the queued kind this migration adds. That
// compatibility step needs an entry beside the column-restoration migration.
func TestRollbackOrderListIncludesUpdateAskCleanup(t *testing.T) {
	requireDocumentedRollbackEntry(t, "20261113082214_outbox_kinds_with_the_update_ask",
		"docs/kubernetes.md#rolling-back-the-release-whose-update-round-ends-at-its-bound")
}
