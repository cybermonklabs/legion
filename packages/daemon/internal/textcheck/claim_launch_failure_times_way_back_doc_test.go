package textcheck

// Reads docs/kubernetes.md and docs/rollbacks/*.md.

import "testing"

// The way back of the release that holds a claim to its failed launches within the hour stands in
// two files: the header of store migration 20261205212853_claim_launch_failure_times, which ships
// the block with the migration, and a fenced block of the migration's rollback file,
// docs/rollbacks/20261205212853_claim_launch_failure_times.md, under "Rolling back the release that
// holds a claim to its failed launches within the hour", which is where an operator reads it at a
// rollback.
const (
	claimLaunchFailureTimesVersion        = 20261205212853
	claimLaunchFailureTimesWayBackSection = "Rolling back the release that holds a claim to its failed launches within the hour"
	claimLaunchFailureTimesWayBackMark    = "delete from schema_version where version = 20261205212853;"
)

// The rollback file's way back of the release that holds a claim to its failed launches within the
// hour is the block the migration's header carries, line for line, and its entry links that
// section.
func TestTheClaimLaunchFailureTimesWayBackIsOneTextInTheHeaderAndTheRollbackFile(t *testing.T) {
	migration := migrationNames(t, claimLaunchFailureTimesVersion)[0]
	name := "the header of " + migration
	assertIsTheGuidesBlock(t, heldBlock{Text: headersWayBack(t, claimLaunchFailureTimesVersion, name), Name: name, Label: "the header",
		Why: "the store's tests run the header's block and an operator the rollback file's"},
		claimLaunchFailureTimesWayBackSection, claimLaunchFailureTimesWayBackMark)
	if err := entryLinkIn(shippedPages(t), migration, claimLaunchFailureTimesWayBackSection); err != nil {
		t.Error(err)
	}
}
