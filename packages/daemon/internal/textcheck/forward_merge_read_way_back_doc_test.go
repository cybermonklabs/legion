package textcheck

// This test reads the forward-merge read's migration through migrations.WayBack, as the other ways
// back of this package do, and the guide and the rollback files under ../../../.., so those are its
// rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheForwardMergeReadWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheForwardMergeReadWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that records the read of a head pushed in merging stands in two
// files: the header of store migration 20261207035212_forward_merge_read, which ships the block with
// the migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261207035212_forward_merge_read.md, under "Rolling back the release that records
// the read of a head pushed in merging", which is where an operator reads it at a rollback. This
// test holds the rollback file's block to the header's, as the cap prompt's way back is held
// (cap_prompt_way_back_doc_test.go).
const (
	// forwardMergeReadVersion is the migration whose header carries the block.
	forwardMergeReadVersion = 20261207035212
	// forwardMergeReadWayBackSection is the heading of the rollback file's section that gives the
	// way back.
	forwardMergeReadWayBackSection = "Rolling back the release that records the read of a head pushed in merging"
	// forwardMergeReadWayBackMark is the line that deletes the migration's version row, which no
	// other rollback's block carries.
	forwardMergeReadWayBackMark = "delete from schema_version where version = 20261207035212;"
)

// The rollback file's way back of the release that records the read of a head pushed in merging
// is the block the migration's header carries, line for line. An edit to either side alone fails
// here: a line changed in the rollback file and not in the header would otherwise never reach the
// test that runs the header's block.
func TestTheForwardMergeReadWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	name := "the header of " + migrationNames(t, forwardMergeReadVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, forwardMergeReadVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		forwardMergeReadWayBackSection, forwardMergeReadWayBackMark)
}
