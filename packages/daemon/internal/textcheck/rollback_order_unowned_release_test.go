package textcheck

import "testing"

// The earlier daemon treats an unowned release mark as an idle teardown. The
// documented rollback deletes those marks even though it keeps the kind column.
func TestRollbackOrderListIncludesUnownedReleaseMarks(t *testing.T) {
	requireDocumentedRollbackEntry(t, "20261111001612_issue_release_kind",
		"docs/kubernetes.md#rolling-back-idle-release")
}
