package admit

import (
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestABootHoldsAnAdmittedRootItsCatchUpHasNotReached(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		catchUp bool
		boots   phase.Phase
	}{
		{name: "the boot's catch-up holds the root", catchUp: true, boots: phase.Admitted},
		{name: "nothing holds the root", boots: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-100", "A")
			if tc.catchUp {
				admission.HoldForCatchUp("LEGION-100")
			}

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Title: "LEGION-100", Status: "in_progress",
					Rank: "A", HandedOver: handed, LastSeq: 1},
			}, 1, 1, false)
			if got := issue(t, pool, "LEGION-100").Phase; got != tc.boots {
				t.Fatalf("the root after the boot = %s, want %s", got, tc.boots)
			}
		})
	}
}
