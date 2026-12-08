package textcheck

// This test reads the launch-profile migration through migrations.WayBack, as the other ways back
// of this package do, and the guide and the rollback files under ../../../.., so those are its
// rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheLaunchProfileWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheLaunchProfileWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that records each launch's role profile stands in two files: the
// header of store migration 20261205230000_launch_profile, which ships the block with the
// migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261205230000_launch_profile.md, under "Rolling back the release that records
// each launch's role profile", which is where an operator reads it at a rollback.
const (
	launchProfileVersion        = 20261205230000
	launchProfileWayBackSection = "Rolling back the release that records each launch's role profile"
	launchProfileWayBackMark    = "delete from schema_version where version = 20261205230000;"
)

// The rollback file's way back of the release that records each launch's role profile is the
// block the migration's header carries, line for line, and its entry links that section.
func TestTheLaunchProfileWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, launchProfileVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, launchProfileVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		launchProfileWayBackSection, launchProfileWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, launchProfileWayBackSection); err != nil {
		t.Error(err)
	}
}
