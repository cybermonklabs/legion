package daemon

import "testing"

func TestTheReleaseBeforeTheSharedRepairLosesWhatItsWayBackRefuses(t *testing.T) {
	for _, state := range []string{"two-owed-steps", "restored-across-runs"} {
		t.Run(state, func(t *testing.T) {
			c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}
			c.gates(bothDesignSteps...)
			c.runner.gatedSteps = bothDesignSteps
			c.run(c.connect(), c.handler())
			sent := loadApprovalState(t, c.pool, state)
			c.approvalsAre("before the reports")
			c.refusedByTheRecipient(sent["criteria"], "late-of-the-criteria")
			c.approvalsAre("once the criteria's catch-up was reported unread", "criteria artifact-criteria 7/8")
			c.refusedByTheRecipient(sent["spec"], "late-of-the-spec")
			c.approvalsAre("once the spec's catch-up was reported unread too: the spec's is lost", "criteria artifact-criteria 7/8")
		})
	}
}
