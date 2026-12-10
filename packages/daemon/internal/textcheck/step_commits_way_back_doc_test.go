package textcheck

// This test reads the step-commits migration through migrations.WayBack, as the other ways back of
// this package do, and the guide and the rollback files under ../../../.., so those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheStepCommitsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheStepCommitsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that names the commits of each step's run stands in two files: the
// header of store migration 20261208143936_step_commits, which ships the block with the migration,
// and a fenced block of the migration's rollback file, docs/rollbacks/20261208143936_step_commits.md,
// under "Rolling back the release that names the commits of each step's run", which is where an
// operator reads it at a rollback.
// The release rollback order runs legacy reviewer runs and every other addition of the later
// step-run release first. The step-run way back preserves the commit columns and record, so this
// older release's way back strips the record keys and drops those columns afterward.
const (
	stepCommitsVersion        = 20261208143936
	stepCommitsWayBackSection = "Rolling back the release that names the commits of each step's run"
	stepCommitsWayBackMark    = "delete from schema_version where version = 20261208143936;"
)

// The rollback file's way back of the release that names the commits of each step's run is the
// block the migration's header carries, line for line, and its entry links that section.
func TestTheStepCommitsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, stepCommitsVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, stepCommitsVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		stepCommitsWayBackSection, stepCommitsWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, stepCommitsWayBackSection); err != nil {
		t.Error(err)
	}
}
