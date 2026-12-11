package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A fresh acceptance agent whose entry lost its task is started again with that task and entry;
// `acceptance:owner` starts no phase worker.
func TestTheEntryRepairResumesAFreshAcceptanceAgentThatLostItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		words  []string
		starts bool
	}{
		{"fresh acceptance", []string{"implementer", "acceptance"}, true},
		{"owner acceptance", []string{"implementer", "acceptance:owner"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			const root, key = "LEGION-760", "LEGION-761"
			seedTreeAndMember(t, pool, root, key, phase.Accepting, 1, false)
			seedKeptSlotPlan(t, pool, key, 2, tc.words...)
			token := agentToken(t, key, claim.Agent(claim.RoleAcceptance))
			seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleAcceptance, Claim: token}, seededEntry, seededEntryTask(key), fixedNow)
			tick(t, pool, quiet(t, 1), "converge-pass-1")
			starts := convergeStarts(t, pool, key)
			if !tc.starts {
				if len(starts) != 0 {
					t.Fatalf("owner acceptance started phase workers: %+v", starts)
				}
				return
			}
			want := convergeStart{role: claim.RoleAcceptance, task: seededEntryTask(key), entry: seededEntry}
			if len(starts) != 1 || (convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
				t.Fatalf("fresh acceptance starts = %+v, want %+v", starts, want)
			}
		})
	}
}
