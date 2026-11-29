package textcheck

// This test reads the sub-owners' migration through migrations.All, as
// run_retros_way_back_doc_test.go reads the run retros', and internal/store's
// migration_20261129053302_test.go, which runs that migration's way back, reads no text outside its
// package, so the guide is this one's one row.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheSubOwnersWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that holds a task at its parts stands in two files: the header of
// store migration 20261129053302_sub_owners, which ships the block with the migration, and a fenced
// block of docs/kubernetes.md, under "Rolling back the release that holds a task at its parts",
// which is where an operator reads it at a rollback. internal/store's
// TestMigrationSubOwnersWayBackStandsEachTaskAtItsPartsAtNoAct and
// TestTheStoreOfTheReleaseBeforeTakesTheMigrationOfParts run the header's block over a store and
// read what it leaves; this test holds the guide's block to that one, as the run retros' way back is
// held (run_retros_way_back_doc_test.go).
const (
	// subOwnersVersion is the migration whose header carries the block.
	subOwnersVersion = 20261129053302
	// subOwnersWayBackSection is the heading of the guide's section that gives the way back.
	subOwnersWayBackSection = "Rolling back the release that holds a task at its parts"
	// subOwnersWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	subOwnersWayBackMark = "delete from schema_version where version = 20261129053302;"
)

// The guide's way back of the release that holds a task at its parts is the block the migration's
// header carries, line for line. An edit to either side alone fails here: a line changed in the
// guide and not in the header would otherwise never reach the tests that run the header's block.
func TestTheSubOwnersWayBackIsOneTextInTheHeaderAndTheGuide(t *testing.T) {
	name := "the header of " + migrationNames(t, subOwnersVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, subOwnersVersion, name), Name: name, Label: "the header",
		Why: "internal/store's tests run the header's block and an operator the guide's"},
		subOwnersWayBackSection, subOwnersWayBackMark)
}
