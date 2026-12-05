package textcheck

// internal/store's plan_needs_way_back_test.go runs the committed copy beside it and reads no text
// outside its package; this file holds the copy to the guide. textcheck_test's data holds the copy,
// the guide and the rollback files
// (//packages/daemon/internal/store:plan_needs_way_back_extract.txt, //:docs/kubernetes.md and
// //:reads_daemon_textcheck in BUILD.bazel), so a change to one of them reaches this test.

import "testing"

// The way back of the release that records each task's needs runs no migration, so no migration
// header carries it. It stands in two files: a fenced block of docs/kubernetes.md, under "Rolling
// back the release that records each task's needs", which is where an operator reads it at a
// rollback, and its committed copy beside internal/store, whose
// TestThePlanNeedsWayBackLetsTheReleaseBeforeDecodeItsProjectsPlanRecords runs the copy over
// queued rows of two projects and decodes what it leaves as the release before does.
const (
	// planNeedsWayBackExtract is the committed copy, read from the package whose test runs it.
	planNeedsWayBackExtract = "../store/plan_needs_way_back_extract.txt"
	// planNeedsWayBackSection is the heading of the guide's section that gives the way back.
	planNeedsWayBackSection = "Rolling back the release that records each task's needs"
	// planNeedsWayBackMark is the first line of the statement, which no other rollback's block
	// carries.
	planNeedsWayBackMark = "update outbox set payload = jsonb_set(payload, '{tasks}',"
)

// The committed copy of the needs' way back is the guide's own block, line for line. An edit to
// either side alone fails here: a line changed in the guide and not in the copy would otherwise
// never reach the store's test, which runs the copy and not the guide.
func TestThePlanNeedsWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	assertTheExtractIsTheGuidesBlock(t, planNeedsWayBackExtract, planNeedsWayBackSection, planNeedsWayBackMark)
}
