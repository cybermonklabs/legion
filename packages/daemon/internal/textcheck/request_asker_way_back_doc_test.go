package textcheck

// This test reads the request-asker migration through migrations.WayBack, as the other ways back
// of this package do, and the guide under ../../../.., so the guide is its one row.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheRequestAskerWayBackIsOneTextInTheHeaderAndTheGuide (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release whose request on a closed issue starts one next change, to the
// release before it, stands in two files: the header of store migration
// 20261129024150_request_asker, the one migration of that release, which ships the block with the
// migration, and a fenced block of docs/kubernetes.md, under "Rolling back the release whose
// request on a closed issue starts one next change", which is where an operator reads it at a
// rollback. This test holds the guide's block to the header's, as the merged-new-work way back is
// held (merged_new_work_way_back_doc_test.go).
const (
	// requestAskerVersion is the migration whose header carries the block.
	requestAskerVersion = 20261129024150
	// requestAskerWayBackSection is the heading of the guide's section that gives the way back.
	requestAskerWayBackSection = "Rolling back the release whose request on a closed issue starts one next change"
	// requestAskerWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	requestAskerWayBackMark = "delete from schema_version where version = 20261129024150;"
)

// The guide's way back of the release whose request on a closed issue starts one next change is
// the block the migration's header carries, line for line. An edit to either side alone fails
// here: a line changed in the guide and not in the header would otherwise never reach the test
// that runs the header's block.
func TestTheRequestAskerWayBackIsOneTextInTheHeaderAndTheGuide(t *testing.T) {
	name := "the header of " + migrationNames(t, requestAskerVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, requestAskerVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the guide's"},
		requestAskerWayBackSection, requestAskerWayBackMark)
}
