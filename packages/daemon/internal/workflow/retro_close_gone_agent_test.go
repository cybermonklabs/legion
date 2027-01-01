package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestARetroAfterACloseOnAnAgentWhoseClaimAlreadyFailedEndsAtTheClose holds the retro after a close whose agent's claim
// failed before the close. The close names the running agent (retroCloseRunning) and hands it no task, and the
// claim's failure came before the retro opened, so no failure fact ends it later: the close ends it at once, stopped by
// its agent's going. An agent whose claim still runs, or has a start queued that launches it again, keeps its retro.
func TestARetroAfterACloseOnAnAgentWhoseClaimAlreadyFailedEndsAtTheClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		state       string
		startQueued bool
		wantEnded   bool
	}{
		{name: "the agent's claim is exhausted", state: "exhausted", wantEnded: true},
		{name: "the agent's claim is failed", state: "failed", wantEnded: true},
		{name: "the control: the agent's claim is queued", state: "queued"},
		{name: "the control: the agent's claim is exhausted with a start still queued", state: "exhausted", startQueued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			startRetroFixtureRun(t, r, "LEGION-209")
			seedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, tc.state, "ses-implementer")
			if !tc.startQueued {
				// The implementer's start was delivered long ago, as it is for a claim that has since failed.
				if _, err := r.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = 'LEGION-209'
					and payload->>'op' = 'start'`); err != nil {
					t.Fatal(err)
				}
			}
			r.person(t, "LEGION-209", "done")
			agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
			row, found := runRetroOf(t, r.pool, "LEGION-209", 3)
			if !found || row.agent != agent {
				t.Fatalf("the run_retros row after the close = %+v (found %t), want the retro on the implementer's own claim %s", row, found, agent)
			}
			if !tc.wantEnded {
				if !row.open() {
					t.Fatalf("the retro after the close on an agent whose claim is %s (start queued %t) = %+v, want it open", tc.state,
						tc.startQueued, row)
				}
				return
			}
			if row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndAgentGone {
				t.Fatalf("the retro after the close on an agent whose claim is already %s = %+v, want it ended at the close, stopped by its "+
					"agent's going", tc.state, row)
			}
		})
	}
}
