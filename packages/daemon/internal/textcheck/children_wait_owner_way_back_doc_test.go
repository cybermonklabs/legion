package textcheck

// This test reads the children-wait-owner migration through migrations.WayBack, as the other ways
// back of this package do, and the guide and the rollback files under ../../../.., so those are its
// rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheChildrenWaitOwnerWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheChildrenWaitOwnerWayBackIsOneTextInTheHeaderAndTheRollbackFile and TestTheLegacyReviewerRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the owner of an issue's wait on its open children stands in two files: the header
// of store migration 20261209072212_children_wait_owner, which ships the block with the migration,
// and a fenced block of the migration's rollback file, docs/rollbacks/20261209072212_children_wait_owner.md,
// under "Rolling back the owner of a wait on open children", which is where an operator reads it
// at a rollback. This test holds the rollback file's block to the header's, as the step runs' way
// back is held (step_runs_way_back_doc_test.go).
// The release rollback order runs legacy reviewer runs before this way back, then declared waits
// and step runs, before the older step-commits release.
const (
	// childrenWaitOwnerVersion is the migration whose header carries the block.
	childrenWaitOwnerVersion = 20261209072212
	// childrenWaitOwnerWayBackSection is the heading of the rollback file's section that gives the
	// way back.
	childrenWaitOwnerWayBackSection = "Rolling back the owner of a wait on open children"
	// childrenWaitOwnerWayBackMark is the line that deletes the migration's version row, which no
	// other rollback's block carries.
	childrenWaitOwnerWayBackMark = "delete from schema_version where version = 20261209072212;"
)

// The rollback file's way back of the owner of a wait on open children is the block the
// migration's header carries, line for line. An edit to either side alone fails here: a line
// changed in the rollback file and not in the header would otherwise never reach the store's tests,
// which run the header's block.
func TestTheChildrenWaitOwnerWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	name := "the header of " + migrationNames(t, childrenWaitOwnerVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, childrenWaitOwnerVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		childrenWaitOwnerWayBackSection, childrenWaitOwnerWayBackMark)
}

// The legacy-reviewer cleanup is a way back too: deleting only its version row must stay in the
// operator's page as the header's executable transaction, before the other step-run rollbacks.
func TestTheLegacyReviewerRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	const version = 20261210084214
	name := "the header of " + migrationNames(t, version)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, version, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		"Rolling back the release that gives an earlier reviewer's decision its run",
		"delete from schema_version where version = 20261210084214;")
}
