package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A start of a role's step clears the completion its row carries there (clearHandoff's
// phaseHandoff, CompletedAt among it), so the workflow core, which reads a row's completion from
// CompletedAt alone (the loader's rowAt), reads the started run's report as not yet taken: the
// copy's premise on the run's start. Each row is seeded as a new generation's clear leaves it
// (record.Store.ClearGeneration): its claim and its completion kept, its handoff gone, on no step.
// Two starts read it: the gate's opening of a run's first step, the implementer's, on a plan of one
// task, which moves the row to step 1 of task a; and the move of a child with no plan rows from its
// retro into merging, the merger's, which moves the row to the merge of the task default, whose
// rows a run with no plan rows keeps. Each case first reads the completion in the record, so a row
// seeded with none proves nothing.
func TestPremiseAStartClearsTheCompletionOfItsRolesRow(t *testing.T) {
	t.Parallel()
	completed := stepClock.Add(-time.Hour)
	seeded := func(t *testing.T, rows map[rowStep]record.PhaseRow) {
		t.Helper()
		if row, ok := rows[rowStep{}]; len(rows) != 1 || !ok || !row.CompletedAt.Equal(completed) {
			t.Fatalf("the seeded rows = %+v, want one of no step completed at %s: this case proves nothing", rows, completed)
		}
	}
	cleared := func(t *testing.T, rows map[rowStep]record.PhaseRow, at rowStep) {
		t.Helper()
		if row, ok := rows[at]; len(rows) != 1 || !ok || !row.CompletedAt.IsZero() || row.Completed() {
			t.Fatalf("after the start the role's rows = %+v, want one, of step %+v, with no completion", rows, at)
		}
	}
	t.Run("the gate's opening of a run's first step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := textEngine()
		root := stepRootAt(t, pool, "LEGION-208", phase.Admitted, 2)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, root.Key, claim.RoleImplementer),
			CompletedAt: completed})
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		seeded(t, rolesRows(t, pool, root.Key, claim.RoleImplementer))
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		cleared(t, rolesRows(t, pool, root.Key, claim.RoleImplementer), rowStep{"a", 1})
	})
	t.Run("the move of a child with no plan rows into merging", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
		engine := stepEngine(nil)
		stepChild(t, pool, "LEGION-209", phase.Retro, nil)
		seedChildPR(t, pool, record.PullRequestOpen)
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleMerger, Claim: wakeTokenOf(t, "LEGION-209", claim.RoleMerger),
			CompletedAt: completed})
		seeded(t, rolesRows(t, pool, "LEGION-209", claim.RoleMerger))
		move(t, pool, engine, "LEGION-209", TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
		if runs := mergeRuns(t, pool, "LEGION-209"); runs != 1 {
			t.Fatalf("the move into merging started %d runs of the merge, want 1: this case proves nothing", runs)
		}
		cleared(t, rolesRows(t, pool, "LEGION-209", claim.RoleMerger), rowStep{"default", 0})
	})
}
