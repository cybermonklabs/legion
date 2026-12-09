package textcheck

import "testing"

// The way back of the release that names the commits of each step's run stands in two files: the
// header of store migration 20261208143936_step_commits, which ships the block with the migration,
// and a fenced block of the migration's rollback file, docs/rollbacks/20261208143936_step_commits.md,
// under "Rolling back the release that names the commits of each step's run", which is where an
// operator reads it at a rollback.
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
