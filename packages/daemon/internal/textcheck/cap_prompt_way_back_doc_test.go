package textcheck

// This test reads the cap prompt's migration through migrations.WayBack, as the other ways back of
// this package do, and the guide and the rollback files under ../../../.., so those are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheCapPromptWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheCapPromptWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that keeps the cap's prompt for its agent stands in two files: the
// header of store migration 20261204085751_cap_prompt, which ships the block with the migration,
// and a fenced block of the migration's rollback file, docs/rollbacks/20261204085751_cap_prompt.md,
// under "Rolling back the release that keeps the cap's prompt for its agent", which is where an
// operator reads it at a rollback. This test holds the rollback file's block to the header's, as
// the branch refusals' way back is held (branch_refusals_way_back_doc_test.go).
const (
	// capPromptVersion is the migration whose header carries the block.
	capPromptVersion = 20261204085751
	// capPromptWayBackSection is the heading of the rollback file's section that gives the way
	// back.
	capPromptWayBackSection = "Rolling back the release that keeps the cap's prompt for its agent"
	// capPromptWayBackMark is the line that deletes the migration's version row, which no other
	// rollback's block carries.
	capPromptWayBackMark = "delete from schema_version where version = 20261204085751;"
)

// The rollback file's way back of the release that keeps the cap's prompt for its agent is the
// block the migration's header carries, line for line. An edit to either side alone fails here: a
// line changed in the rollback file and not in the header would otherwise never reach the test
// that runs the header's block.
func TestTheCapPromptWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	name := "the header of " + migrationNames(t, capPromptVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, capPromptVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		capPromptWayBackSection, capPromptWayBackMark)
}
