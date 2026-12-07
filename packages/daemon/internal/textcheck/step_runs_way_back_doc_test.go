package textcheck

// This test reads the step-runs migration through migrations.WayBack, as the other ways back of
// this package do, and the guide and the rollback files under ../../../.., so those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheStepRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheStepRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that stores one row for each run of a step stands in two files: the
// header of store migration 20261207052831_step_runs, which ships the block with the migration,
// and a fenced block of the migration's rollback file, docs/rollbacks/20261207052831_step_runs.md,
// under "Rolling back the release that stores one row for each run of a step", which is where an
// operator reads it at a rollback. This test holds the rollback file's block to the header's, as
// the tree run's way back is held (tree_run_way_back_doc_test.go).
const (
	// stepRunsVersion is the migration whose header carries the block.
	stepRunsVersion = 20261207052831
	// stepRunsWayBackSection is the heading of the rollback file's section that gives the way back.
	stepRunsWayBackSection = "Rolling back the release that stores one row for each run of a step"
	// stepRunsWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	stepRunsWayBackMark = "delete from schema_version where version = 20261207052831;"
)

// The rollback file's way back of the release that stores one row for each run of a step is the
// block the migration's header carries, line for line. An edit to either side alone fails here: a
// line changed in the rollback file and not in the header would otherwise never reach the test
// that runs the header's block.
func TestTheStepRunsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	name := "the header of " + migrationNames(t, stepRunsVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, stepRunsVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		stepRunsWayBackSection, stepRunsWayBackMark)
}
