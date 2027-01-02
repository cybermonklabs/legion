package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAPendingTaskOfNewsAloneIsNoTaskOfItsPhase(t *testing.T) {
	t.Parallel()
	silent := aSilentImplementer()
	for _, tc := range []struct {
		name  string
		works bool
	}{
		{name: "a task of news alone"},
		{name: "the phase's own task", works: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := aSilentImplementer()
			if got := worker.answer(); got == tc.works {
				t.Errorf("unpromptedPhaseWorker = %t holding %s, want %t: a worker holding no task of its phase is unprompted", got, tc.name, !tc.works)
			}

			architect := record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateIdle, Tree: silent.root.Key}}
			if why, got := owed(architect); got != tc.works {
				t.Errorf("owed = %t (%q) holding %s untaken, want %t", got, why, tc.name, tc.works)
			}
		})
	}
}
