package textcheck

// This test reads the claim-starting-since migration through migrations.WayBack, as the other
// ways back of this package do, and the guide and the rollback files under ../../../.., so those
// are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheClaimStartingSinceWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheClaimStartingSinceWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that dates a claim's start stands in two files: the header of store
// migration 20261205230720_claim_starting_since, which ships the block with the migration, and a
// fenced block of the migration's rollback file, docs/rollbacks/20261205230720_claim_starting_since.md,
// under "Rolling back the release that dates a claim's start", which is where an operator reads it
// at a rollback. internal/store's TestTheClaimStartingSinceWayBackLeavesWhatTheReleaseBeforeReads
// runs the header's block over a store this release wrote and reads what it leaves; this test holds
// the rollback file's block to that one, so the block an operator runs is the block that test
// proves.
const (
	// claimStartingSinceVersion is the migration whose header carries the block.
	claimStartingSinceVersion = 20261205230720
	// claimStartingSinceWayBackSection is the heading of the rollback file's section that gives
	// the way back.
	claimStartingSinceWayBackSection = "Rolling back the release that dates a claim's start"
	// claimStartingSinceWayBackMark is the line that drops the column, which no other rollback's
	// block carries.
	claimStartingSinceWayBackMark = "alter table claims drop column if exists starting_since;"
)

// The rollback file's way back of the release that dates a claim's start is the block the
// migration's header carries, line for line, and its entry links that section. An edit to either
// side alone fails here: a line changed in the rollback file and not in the header would otherwise
// never reach the test that runs the header's block.
func TestTheClaimStartingSinceWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, claimStartingSinceVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, claimStartingSinceVersion, name), Name: name, Label: "the header",
		Why: "internal/store's test runs the header's block and an operator the rollback file's"},
		claimStartingSinceWayBackSection, claimStartingSinceWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, claimStartingSinceWayBackSection); err != nil {
		t.Error(err)
	}
}
