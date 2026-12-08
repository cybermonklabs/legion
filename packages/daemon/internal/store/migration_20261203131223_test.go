package store

import "testing"

// stepSuspensionVersion is the version of the migration this file tests, so the test migrates
// through everything up to it and no further, and reverses it alone.
const stepSuspensionVersion = 20261203131223

// stepSuspensionRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const stepSuspensionRelease = "the release that marks a claim's step suspension and records a delivery's agent"

// 20261203131223 adds claims.step_suspended and pending_task_deliveries.agent, and the release
// writes a new key of a supervise start, releaseResume, the mark a cancelled idle release's resume
// carries (record.SuperviseRequest.ReleaseResume), a key the release before does not know: it
// decodes strictly, so a start left queued with it would fail at every attempt. The way back, the
// last paragraph of the migration's header (migrations.WayBack), takes that key off each queued
// supervise row and leaves every other key and every other row, drops the two columns and deletes
// the version row.
func TestTheReleaseResumeKeyIsTakenOffByTheWayBack(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, stepSuspensionVersion)
	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}`
	checkWayBackTakesKeyOff(t, store, stepSuspensionVersion, stepSuspensionRelease, "releaseResume", start,
		[]droppedColumn{{"claims", "step_suspended"}, {"pending_task_deliveries", "agent"}})
}
