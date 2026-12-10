package textcheck

import "testing"

// The way back of the release that reads the slots stands in two files: the header of store
// migration 20261121103000_slots_reading_times, which ships the block with the migration, and
// docs/rollbacks/20261121103000_slots_reading_times.md, which gives an operator the same block.
// internal/store's TestTheSlotsReadingWayBackLeavesWhatTheReleaseBeforeReads runs the header's
// block over a store this release wrote and reads what it leaves; this test holds the operator's
// block to that one, so the block an operator runs is the block that test proves. The guide keeps
// a pointer to the rollback page.
const (
	// slotsReadingVersion is the version of the migration whose header carries the block, which
	// migrations.WayBack reads it by and whose name the embedded set gives (migrationNames).
	slotsReadingVersion = 20261121103000
	// slotsReadingWayBackSection is the heading of the rollback page that gives the way back.
	slotsReadingWayBackSection = "Rolling back the release that reads the slots"
	// slotsReadingWayBackMark is the line that deletes the queued tick notices carrying a slots
	// reading, which no other rollback's block carries.
	slotsReadingWayBackMark = "delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'tick' and payload ? 'slots';"
)

// The guide's way back of the release that reads the slots is the block the migration's header
// carries, line for line. An edit to either side alone fails here: a line changed in the guide and
// not in the header would otherwise never reach the test that runs the header's block.
func TestTheSlotsReadingWayBackIsOneTextInTheHeaderAndTheGuide(t *testing.T) {
	name := "the header of " + migrationNames(t, slotsReadingVersion)[0]
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, slotsReadingVersion, name), Name: name, Label: "the header",
		Why: "internal/store's test runs the header's block and an operator the guide's"},
		slotsReadingWayBackSection, slotsReadingWayBackMark)
}

// The rollback documentation sends an operator from the migration of the release that reads the
// slots to that release's own way back: the migration entry links the section that gives the
// block, held where a reader follows it (entryLinkIn).
func TestTheSlotsReadingMigrationsEntryLinksItsWayBack(t *testing.T) {
	migration := migrationNames(t, slotsReadingVersion)[0]
	if err := entryLinkIn(shippedPages(t), migration, slotsReadingWayBackSection); err != nil {
		t.Errorf("%s: %v", rollbackFile(migration), err)
	}
}
