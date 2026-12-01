package textcheck

// This test reads the branch-refusals migration through migrations.WayBack, as the other ways back
// of this package do, and the guide under ../../../.., so the guide is its one row.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheBranchRefusalsWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that ends a branch row GitHub refuses for good stands in two files:
// the header of store migration 20261130081103_branch_refusals, which ships the block with the
// migration, and a fenced block of docs/kubernetes.md, under "Rolling back the release that ends a
// branch row GitHub refuses for good", which is where an operator reads it at a rollback. This test
// holds the guide's block to the header's, as the merged-new-work way back is held
// (merged_new_work_way_back_doc_test.go).
const (
	// branchRefusalsVersion is the migration whose header carries the block.
	branchRefusalsVersion = 20261130081103
	// branchRefusalsWayBackSection is the heading of the guide's section that gives the way back.
	branchRefusalsWayBackSection = "Rolling back the release that ends a branch row GitHub refuses for good"
	// branchRefusalsWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	branchRefusalsWayBackMark = "delete from schema_version where version = 20261130081103;"
)

// The guide's way back of the release that ends a branch row GitHub refuses for good is the block
// the migration's header carries, line for line. An edit to either side alone fails here: a line
// changed in the guide and not in the header would otherwise never reach the test that runs the
// header's block.
func TestTheBranchRefusalsWayBackIsOneTextInTheHeaderAndTheGuide(t *testing.T) {
	name := "the header of " + migrationNames(t, branchRefusalsVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, branchRefusalsVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the guide's"},
		branchRefusalsWayBackSection, branchRefusalsWayBackMark)
}
