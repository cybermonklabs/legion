package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Admission's repair of a role behind the entry its phases row names (resumeSlottedWorkers,
// through owedEntryRoles and phaseWorkerOf) reaches the fresh agent of acceptance that lost its
// task: a member at accepting on `implementer acceptance`, past its review and holding no slot,
// whose agent of the step `acceptance` with no key holds no claim, is sent the work of the entry
// its phases row names, as the checker of a step is. Under `implementer acceptance:owner` the
// place is the owner's, which no phase worker works, and the same row starts nothing.
func TestTheEntryRepairResumesAFreshAcceptanceAgentThatLostItsTask(t *testing.T) {
	// Not parallel: this package's tests run one at a time, as every file of it does but
	// first_step_slot_test.go, so each migrated database is made while no other test of it runs.
	for _, tc := range []struct {
		name   string
		words  []string
		starts bool
	}{
		{name: "the fresh agent's acceptance", words: []string{"implementer", "acceptance"}, starts: true},
		{name: "the owner's acceptance", words: []string{"implementer", "acceptance:owner"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const root, key = "LEGION-760", "LEGION-761"
			seedTreeAndMember(t, pool, root, key, phase.Accepting, 1, false)
			runAtStep(t, pool, key, 1, 2, tc.words...)
			token := keyedToken(t, key, claim.Agent(claim.RoleAcceptance))
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: key, Role: claim.RoleAcceptance, Claim: token,
					Entry: seededEntry, EntryTask: seededEntryTask(key), EntryRaisedAt: fixedNow}); err != nil {
					t.Fatalf("record the acceptance's phases row of %s: %v", key, err)
				}
			})

			tick(t, pool, quiet(t, 1), "converge-pass-1")

			starts := convergeStarts(t, pool, key)
			if !tc.starts {
				if len(starts) != 0 {
					t.Fatalf("the start rows of %s = %+v, want none: the owner works its acceptance, and no phase worker does", key, starts)
				}
				return
			}
			if want := (convergeStart{role: claim.RoleAcceptance, task: seededEntryTask(key), entry: seededEntry}); len(starts) != 1 ||
				(convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
				t.Fatalf("the start rows of %s = %+v, want the one start of its agent of acceptance carrying the work of entry %d: that agent holds no claim, so it was given nothing", key, starts, seededEntry)
			}
		})
	}
}
