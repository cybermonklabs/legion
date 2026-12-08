package textcheck

import "testing"

// The migration's header assigns its row cleanup to this rollback section. The
// cleanup remains a way back even though it keeps the schema and version row.
func TestRollbackOrderListIncludesVolumeTrimNotices(t *testing.T) {
	requireDocumentedRollbackEntry(t, "20261111090000_volume_trim_notices",
		"docs/kubernetes.md#rolling-back-below-the-release-that-trims-an-issue-pods-volume")
}

// These regression witnesses are not a complete inventory of the ways back that
// the embedded reader does not return. The source census still supplies that.
func requireDocumentedRollbackEntry(t *testing.T, migration, source string) {
	t.Helper()
	units, err := readRollbackOrderList(shippedText(t, rollbackReadme))
	if err != nil {
		t.Fatal(err)
	}
	for _, unit := range units {
		for _, entry := range unit.Entries {
			if entry.Name == migration {
				return
			}
		}
	}
	t.Fatalf("%s: missing %s, whose documented way back is in %s", rollbackReadme, migration, source)
}
