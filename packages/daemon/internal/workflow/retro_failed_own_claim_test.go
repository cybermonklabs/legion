package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestARetroAfterACloseEndsWhenItsAgentsOwnClaimFailsAsTheDaemonNamesIt holds the end of a retro after the close
// whose agent is its role's own claim, by the failure fact the daemon writes for that claim. The daemon names a role's
// own claim "" in the fact (intake.NamedClaim), and the retro names its agent in full.
func TestARetroAfterACloseEndsWhenItsAgentsOwnClaimFailsAsTheDaemonNamesIt(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	startRetroFixtureRun(t, r, "LEGION-209")
	r.person(t, "LEGION-209", "done")
	agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() || row.agent != agent {
		t.Fatalf("the run_retros row after the close = %+v (found %t), want the retro open on the implementer's own claim %s", row, found, agent)
	}

	failed := intake.ClaimFailedOf(supervise.Claim{Token: claim.Token(agent), Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleImplementer, State: supervise.StateExhausted, Failure: "the pod ended", FailureCause: supervise.CauseDied},
		supervise.Limits{LaunchFailures: 1})
	if failed.Claim != "" {
		t.Fatalf("the daemon's failure fact names the implementer's own claim %q, want \"\": this test holds the name the daemon gives it", failed.Claim)
	}
	r.apply("claim-failed:LEGION-209:implementer", failed)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.ended == nil || row.outcome != record.RetroOutcomeStopped ||
		row.endedBy != record.RetroEndAgentGone {
		t.Fatalf("the run_retros row at its agent's failure = %+v (found %t), want it ended stopped by its agent's going", row, found)
	}
}
