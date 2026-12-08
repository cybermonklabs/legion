package textcheck

// This test reads the stacked-merge-snapshots migration through migrations.WayBack, as the other
// ways back of this package do, and the guide and the rollback files under ../../../.., so those
// are its rows.
//ci:reads docs/kubernetes.md `packages/daemon/internal/textcheck/waiting_line_texts_test.go#shippedText` reads it under ../../../.. for TestTheStackedMergeSnapshotsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)
//ci:reads docs/rollbacks/*.md `packages/daemon/internal/textcheck/way_back_doc_test.go#shippedPages` reads them under ../../../.. (shippedText) for TestTheStackedMergeSnapshotsWayBackIsOneTextInTheHeaderAndTheRollbackFile (through `packages/daemon/internal/textcheck/way_back_doc_test.go#wayBackBlockOfTheGuide`)

import "testing"

// The way back of the release that clears stacked merge snapshots stands in two files: the header
// of store migration 20261204000500_stacked_merge_snapshots, which ships the block with the
// migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261204000500_stacked_merge_snapshots.md, under "Rolling back the release that
// clears stacked merge snapshots", which is where an operator reads it at a rollback.
const (
	stackedMergeSnapshotsVersion        = 20261204000500
	stackedMergeSnapshotsWayBackSection = "Rolling back the release that clears stacked merge snapshots"
	stackedMergeSnapshotsWayBackMark    = "delete from schema_version where version = 20261204000500;"
)

// The rollback file's way back of the release that clears stacked merge snapshots is the block the
// migration's header carries, line for line, and its entry links that section.
func TestTheStackedMergeSnapshotsWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, stackedMergeSnapshotsVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, stackedMergeSnapshotsVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		stackedMergeSnapshotsWayBackSection, stackedMergeSnapshotsWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, stackedMergeSnapshotsWayBackSection); err != nil {
		t.Error(err)
	}
}
