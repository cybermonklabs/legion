package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestARetroAfterACloseOnAnAgentWhoseClaimAlreadyFailedEndsAtTheClose holds the retro after a close whose agent's claim
// failed before the close. The issue stands in its retro phase, whose start was delivered, so the close names the
// running agent (retroCloseRunning) and hands it no task. The claim's failure came before the retro opened, so no
// failure fact ends it later: the close ends it at once, stopped by its agent's going. An agent whose claim still runs
// keeps its retro, and so does a failed agent whose retro start is still queued: that start launches it again, and the
// close takes the queued start's path (retroCloseQueued).
func TestARetroAfterACloseOnAnAgentWhoseClaimAlreadyFailedEndsAtTheClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		state       string
		startQueued bool
		wantEnded   bool
	}{
		// The store keeps an exhausted claim as failed, so "failed" stands for both.
		{name: "the agent's claim is failed", state: "failed", wantEnded: true},
		{name: "the control: the agent's claim is queued", state: "queued"},
		{name: "the control: the agent's claim is failed with its retro start still queued", state: "failed", startQueued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			seedStepsPlan(t, r.pool, "LEGION-209", 3, "implementer")
			startRetroFixtureRun(t, r, "LEGION-209")
			walksTodaysLine(t, r.pool, "LEGION-209", 3)
			move(t, r.pool, r.engine, "LEGION-209", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			issueStandsIn(t, r.pool, "LEGION-209", phase.Retro)
			seedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, tc.state, "ses-implementer")
			if !tc.startQueued {
				// The start of the retro phase was delivered, as it is for a claim that ran and has since failed.
				if _, err := r.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = 'LEGION-209'
					and payload->>'op' = 'start'`); err != nil {
					t.Fatal(err)
				}
			}
			mark := lastOutboxID(t, r.pool)
			r.person(t, "LEGION-209", "done")
			agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
			row, found := runRetroOf(t, r.pool, "LEGION-209", 3)
			if !found || row.agent != agent || row.openedAt == nil {
				t.Fatalf("UNKNOWN: the run_retros row after the close = %+v (found %t), want the retro opened on the implementer's own claim %s",
					row, found, agent)
			}
			if starts := retroStartsOf(supervisesSince(t, r.pool, "LEGION-209", mark)); !tc.startQueued && len(starts) != 0 {
				t.Fatalf("UNKNOWN: the close queued the retro starts %+v, want none: the close names the running agent and hands it no task",
					starts)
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
