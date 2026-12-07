package textcheck

// This test reads the sub-owners' migration through migrations.WayBack, as the other ways back of
// this package do, and the guide and the rollback files under ../../../.., so those are its rows.
// internal/store's migration_20261207020714_test.go, which runs that migration's way back, reads no
// text outside its package.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheSubOwnersWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheSubOwnersWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that holds a task at its parts stands in two files: the header of
// store migration 20261207020714_sub_owners, which ships the block with the migration, and a fenced
// block of the migration's rollback file, docs/rollbacks/20261207020714_sub_owners.md, under
// "Rolling back the release that holds a task at its parts", which is where an operator reads it at
// a rollback. internal/store's TestMigrationSubOwnersWayBackStandsEachTaskAtItsPartsAtNoAct and
// TestTheStoreOfTheReleaseBeforeTakesTheMigrationOfParts run the header's block over a store and
// read what it leaves; this test holds the rollback file's block to that one.
const (
	// subOwnersVersion is the migration whose header carries the block.
	subOwnersVersion = 20261207020714
	// subOwnersWayBackSection is the heading of the rollback file's section that gives the way back.
	subOwnersWayBackSection = "Rolling back the release that holds a task at its parts"
	// subOwnersWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	subOwnersWayBackMark = "delete from schema_version where version = 20261207020714;"
)

// The rollback file's way back of the release that holds a task at its parts is the block the
// migration's header carries, line for line, and its entry links that section. An edit to either
// side alone fails here: a line changed in the rollback file and not in the header would otherwise
// never reach the tests that run the header's block.
func TestTheSubOwnersWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, subOwnersVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, subOwnersVersion, name), Name: name, Label: "the header",
		Why: "internal/store's tests run the header's block and an operator the rollback file's"},
		subOwnersWayBackSection, subOwnersWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, subOwnersWayBackSection); err != nil {
		t.Error(err)
	}
}
