package textcheck

// This test reads the request-asker migration through migrations.WayBack, as the other ways back
// of this package do, and the guide and the rollback files under ../../../.., so those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheRequestAskerWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheRequestAskerWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release whose request on a closed issue starts one next change, to the
// release before it, stands in two files: the header of store migration
// 20261205184157_request_asker, the one migration of that release, which ships the block with the
// migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261205184157_request_asker.md, under "Rolling back the release whose request on
// a closed issue starts one next change", which is where an operator reads it at a rollback. This
// test holds the rollback file's block to the header's, as the merged-new-work way back is held
// (merged_new_work_way_back_doc_test.go).
const (
	// requestAskerVersion is the migration whose header carries the block.
	requestAskerVersion = 20261205184157
	// requestAskerWayBackSection is the heading of the rollback file's section that gives the way
	// back.
	requestAskerWayBackSection = "Rolling back the release whose request on a closed issue starts one next change"
	// requestAskerWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	requestAskerWayBackMark = "delete from schema_version where version = 20261205184157;"
)

// The rollback file's way back of the release whose request on a closed issue starts one next
// change is the block the migration's header carries, line for line, and its entry links that
// section. An edit to either side alone fails here: a line changed in the rollback file and not in
// the header would otherwise never reach the test that runs the header's block.
func TestTheRequestAskerWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, requestAskerVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, requestAskerVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		requestAskerWayBackSection, requestAskerWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, requestAskerWayBackSection); err != nil {
		t.Error(err)
	}
}
