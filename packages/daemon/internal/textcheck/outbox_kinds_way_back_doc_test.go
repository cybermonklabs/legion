package textcheck

// This test reads the outbox kinds' migration through migrations.WayBack, as the other ways back
// of this package do, and the guide and the rollback files under ../../../.., so those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheOutboxKindsWayBackIsOneTextInTheHeaderAndTheRollbackFile (`packages/daemon/internal/textcheck/way_back_doc_test.go#assertIsTheGuidesBlock`, through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheOutboxKindsWayBackIsOneTextInTheHeaderAndTheRollbackFile (`packages/daemon/internal/textcheck/way_back_doc_test.go#assertIsTheGuidesBlock`, through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that keeps the outbox's kinds in a table stands in two files: the
// header of store migration 20261203030347_outbox_kinds, which ships the block with the migration,
// and a fenced block of docs/rollbacks/20261203030347_outbox_kinds.md, under "Rolling back the
// release that keeps the outbox's kinds in a table", which is where an operator reads it at a
// rollback. internal/store's
// TestTheOutboxKindsWayBackWritesTheCheckFromTheTableAndTheMigrationAppliesAgain runs the header's
// block over a store; this test holds the rollback file's block to that one, so the block an
// operator runs is the block that test proves, as the merged-new-work way back is held
// (merged_new_work_way_back_doc_test.go).
const (
	// outboxKindsVersion is the migration whose header carries the block, which migrations.WayBack
	// reads it by and whose name the embedded set gives (migrationNames).
	outboxKindsVersion = 20261203030347
	// outboxKindsWayBackSection is the heading of the rollback file's section that gives the way
	// back.
	outboxKindsWayBackSection = "Rolling back the release that keeps the outbox's kinds in a table"
	// outboxKindsWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	outboxKindsWayBackMark = "delete from schema_version where version = 20261203030347;"
)

// The rollback file's way back of the release that keeps the outbox's kinds in a table is the
// block the migration's header carries, line for line. An edit to either side alone fails here: a
// line changed in the rollback file and not in the header would otherwise never reach the test that
// runs the header's block.
func TestTheOutboxKindsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	name := "the header of " + migrationNames(t, outboxKindsVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, outboxKindsVersion, name), Name: name, Label: "the header",
		Why: "internal/store's tests run the header's block and an operator the rollback file's"},
		outboxKindsWayBackSection, outboxKindsWayBackMark)
}
