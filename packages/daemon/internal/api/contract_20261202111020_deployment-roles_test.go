package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The test rows of the deployment-roles entry (contract_20261202111020_deployment-roles.go). The
// populated state golden holds LEGION-241's failed checker, a claim of a role of the deployment,
// as a worker and not among its stranded claims: state.json is internal/daemon's composition of
// its seed, and workflow.Stranded reads a phase's worker through phase.RoleFor, which names no role
// at step. So the entry adds one state body, the populated state with that claim among its
// stranded claims (withStrandedChecker), which the records of the state are taken from and the
// shape gate serves at every contract: below the entry its band must drop the claim, and from the
// entry on the field is open.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  deploymentRolesContract,
		states: func(t *testing.T) []State { return []State{withStrandedChecker(populatedState(t))} },
	})
}

// withStrandedChecker is state with LEGION-241's failed checker added after the claims its
// `strandedClaims` holds. The list is copied, so the state handed in is left as it was.
func withStrandedChecker(state State) State {
	state.StrandedClaims = append(slices.Clone(state.StrandedClaims),
		StrandedClaim{Issue: "LEGION-241", Role: "checker", State: string(supervise.StateFailed)})
	return state
}

// withCheckerClaims is withStrandedChecker with the same checker's waiting wake added after the
// wakes state holds and, where state carries an open pause, the pause's wait on its stop after the
// stops it waits on. The lists and the pause are copied, so the state handed in is left as it was.
// The entry's test rows serve the stranded claim alone (withStrandedChecker), so the shape gate's
// case that takes the band's drop away names one field and leaves these two to the tests that read
// them.
func withCheckerClaims(state State) State {
	const checker = "legion-legion-legion-241-checker"
	state = withStrandedChecker(state)
	state.WakesWaiting = append(slices.Clone(state.WakesWaiting), WakeWaiting{Claim: checker, Issue: "LEGION-241",
		Role: "checker", Kind: "launch", DueAt: time.Date(2026, 9, 22, 9, 18, 20, 0, time.UTC)})
	if state.Paused != nil {
		paused := *state.Paused
		paused.WaitsOn = append(slices.Clone(paused.WaitsOn), PauseStopView{Claim: checker, Issue: "LEGION-241",
			Role: "checker", AskedAt: time.Date(2026, 9, 22, 9, 18, 30, 0, time.UTC)})
		state.Paused = &paused
	}
	return state
}
