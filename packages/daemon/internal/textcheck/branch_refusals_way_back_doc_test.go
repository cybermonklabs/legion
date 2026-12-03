package textcheck

// This test reads the branch-refusals migration through migrations.WayBack, as the other ways back
// of this package do, and the guide and the rollback files under ../../../.., so those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheBranchRefusalsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheBranchRefusalsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that ends a branch row GitHub refuses for good stands in two files:
// the header of store migration 20261202160500_branch_refusals, which ships the block with the
// migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261202160500_branch_refusals.md, under "Rolling back the release that ends a
// branch row GitHub refuses for good", which is where an operator reads it at a rollback. This test
// holds the rollback file's block to the header's, as the merged-new-work way back is held
// (merged_new_work_way_back_doc_test.go).
const (
	// branchRefusalsVersion is the migration whose header carries the block.
	branchRefusalsVersion = 20261202160500
	// branchRefusalsWayBackSection is the heading of the rollback file's section that gives the way
	// back.
	branchRefusalsWayBackSection = "Rolling back the release that ends a branch row GitHub refuses for good"
	// branchRefusalsWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	branchRefusalsWayBackMark = "delete from schema_version where version = 20261202160500;"
)

// The rollback file's way back of the release that ends a branch row GitHub refuses for good is
// the block the migration's header carries, line for line. An edit to either side alone fails
// here: a line changed in the rollback file and not in the header would otherwise never reach the
// test that runs the header's block.
func TestTheBranchRefusalsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	name := "the header of " + migrationNames(t, branchRefusalsVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, branchRefusalsVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		branchRefusalsWayBackSection, branchRefusalsWayBackMark)
}
