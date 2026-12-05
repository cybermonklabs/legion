package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner's stop of task a, running or held at its merge, its retro or its implementer's step
// beside task b at the same place, stops the process of a's own step: the step stop names the role
// of a's step (StoppedStepRole on a's copy, which stands held for the stop while b keeps the issue
// standing in that phase) and the claim of the agent that works a's step, read from that role's row
// at a's place (stoppedStepClaim): where a keyed agent works a's step on another claim than the
// role's own, the stop names that claim, so it reaches a's step and not the role's own claim, which
// works b's. Where a's row names the role's own claim, or a has no row yet, the stop names the role
// alone, as before. b's own work goes on: it stays running at its place, and nothing stops it.
//
// The fault it catches is a step stop that names the role alone whatever claim works a's step (its
// control: stopTask at 7dbe43ec, under which every row whose a's row names a keyed agent's claim
// gets a stop with no claim).
func TestAStopOfATaskStopsTheClaimOfItsOwnStepBesideAnotherTasksStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		place    record.TaskPlace
		held     bool
		role     claim.Role
		rowPlace int
		// rowClaim is the agent whose claim a's row names, "" for no row of a's step at all.
		rowClaim claim.Agent
		keyed    bool
	}{
		{"a at its merge beside b at its merge, its merger's row naming a keyed agent's claim", phase.Merging, atMerge, false,
			claim.RoleMerger, 0, "keyed", true},
		{"a held at its merge beside b at its merge, its merger's row naming a keyed agent's claim", phase.Merging, atMerge, true,
			claim.RoleMerger, 0, "keyed", true},
		{"a at its retro beside b at its retro, its implementer's row naming a keyed agent's claim", phase.Retro, atRetro, false,
			claim.RoleImplementer, 0, "keyed", true},
		{"a held at its retro beside b at its retro, its implementer's row naming a keyed agent's claim", phase.Retro, atRetro, true,
			claim.RoleImplementer, 0, "keyed", true},
		{"a at its implementer's step beside b at its implementer's step, its row naming a keyed agent's claim", phase.Implementing, stepPlace(1), false,
			claim.RoleImplementer, 1, "keyed", true},
		{"a held at its implementer's step beside b at its implementer's step, its row naming a keyed agent's claim", phase.Implementing, stepPlace(1), true,
			claim.RoleImplementer, 1, "keyed", true},
		{"control: a at its merge beside b at its merge, its merger's row naming the merger's own claim", phase.Merging, atMerge, false,
			claim.RoleMerger, 0, claim.Agent(claim.RoleMerger), false},
		{"control: a held at its retro beside b at its retro, with no row of its step", phase.Retro, atRetro, true,
			claim.RoleImplementer, 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.at)
			seedMergingPair(t, pool, root, tc.place, tc.place, true)
			if tc.held {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return engine.store.HoldTask(t.Context(), tx, root.Key, root.Generation, "a", "")
				})
			}
			if tc.rowClaim != "" {
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: tc.role, Claim: agentClaim(t, root.Key, tc.rowClaim), Entry: 1,
					StepTask: "a", StepPlace: tc.rowPlace})
			}

			mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskStopped, tc.place)
			assertTask(t, tasks, "b", record.TaskRunning, tc.place)
			var want claim.Token
			if tc.keyed {
				want = agentClaim(t, root.Key, tc.rowClaim)
			}
			if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != tc.role || stops[0].Claim != want {
				t.Fatalf("the step stops of %s = %+v, want the one of a's %s naming the claim %q", root.Key, stops, tc.role, want)
			}
			if suspends := superviseRowsOf(t, pool, root.Key, "suspend"); len(suspends) != 0 {
				t.Fatalf("the stop of a wrote the suspends %+v, want none: b's work goes on", suspends)
			}
		})
	}
}
