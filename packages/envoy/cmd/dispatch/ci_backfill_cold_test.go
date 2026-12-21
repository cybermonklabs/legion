package main

import "testing"

// The lane's cold start (INFRA-7179's ruling on D15): #70 of acme was open before the lane
// started, so GitHub holds statuses of its head that no copy carried. GitHub's newest ci/x there
// is a failure, delivered before the copies came on; an older success of ci/x reaches the lane
// after, and is the only row the record holds of the head. The full backfill must read the head's
// status list, so the record then holds the failure, and ci/x passes nowhere.
func TestTheFullBackfillReadsAHeadOpenBeforeTheLaneStartWhoseOnlyRowIsAnOlderStatus(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	head := backfillSHA(70)
	rig.openPR(70, head)
	// The delayed older success, as the lane delivered it after the copies came on (created a day
	// before every status the fake GitHub lists, storeStatus).
	rig.storeStatus(head, "ci/x", "success", "legion-bot[bot]", 77)
	rig.github.head(head, &fakeHead{statuses: []map[string]any{
		fakeStatus(702, "ci/x", "failure", 10, "legion-bot[bot]", 77),
		fakeStatus(701, "ci/x", "success", 30, "legion-bot[bot]", 77),
	}})
	rig.startIntake()

	if code, out := rig.run("--steady-hour", "acme=5400"); code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	if len(headRequests(rig.github.seen(), head)) == 0 {
		t.Errorf("the full backfill never read %s, a head open before the lane started whose only row is a status the lane delivered late", head)
	}
	if got := rig.heldStatus(head, "ci/x"); got.state != "failure" {
		t.Errorf("ci/x at %s is held as %+v, want GitHub's newest, the failure: the older success passes a check whose head failed", head, got)
	}
}
