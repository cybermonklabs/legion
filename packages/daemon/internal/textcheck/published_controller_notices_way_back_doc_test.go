package textcheck

// This test reads the published-controller-notices migration through migrations.WayBack, as the
// other ways back of this package do, and the guide and the rollback files under ../../../.., so
// those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestThePublishedControllerNoticesWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestThePublishedControllerNoticesWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that keeps each notice published to the controller stands in two
// files: the header of store migration 20261202161332_published_controller_notices, which ships
// the block with the migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261202161332_published_controller_notices.md, under "Rolling back the release
// that keeps each notice published to the controller", which is where an operator reads it at a
// rollback.
const (
	publishedControllerNoticesVersion        = 20261202161332
	publishedControllerNoticesWayBackSection = "Rolling back the release that keeps each notice published to the controller"
	publishedControllerNoticesWayBackMark    = "delete from schema_version where version = 20261202161332;"
)

// The rollback file's way back of the release that keeps each notice published to the controller
// is the block the migration's header carries, line for line, and its entry links that section.
func TestThePublishedControllerNoticesWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, publishedControllerNoticesVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, publishedControllerNoticesVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		publishedControllerNoticesWayBackSection, publishedControllerNoticesWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, publishedControllerNoticesWayBackSection); err != nil {
		t.Error(err)
	}
}
