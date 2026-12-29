package store

import "testing"

const stepSuspensionVersion = 20261203131223

const stepSuspensionRelease = "the release that marks a claim's step suspension and records a delivery's agent"

func TestTheReleaseResumeKeyIsTakenOffByTheWayBack(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, stepSuspensionVersion)
	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}`
	checkWayBackTakesKeyOff(t, store, stepSuspensionVersion, stepSuspensionRelease, "releaseResume", start,
		[]droppedColumn{{"claims", "step_suspended"}, {"pending_task_deliveries", "agent"}})
}
