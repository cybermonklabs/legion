package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// firstPhaseRead is the phase admission reads that the first step of key's run starts in, before
// that step settles the plan (record.ReadFirstPhases), under an open design gate of key's tree and
// engine's prediction, as admission hands it (Engine.FirstSteps), with key read in the same
// transaction.
func firstPhaseRead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) phase.Phase {
	t.Helper()
	approved := 1
	var phases map[string]phase.Phase
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		gates := map[string]record.TreeGate{issue.Tree: {Rows: map[record.DesignStep]record.DesignGate{
			record.DesignStepSpec: {LatestVersion: 1, ApprovedVersion: &approved}}}}
		phases, err = record.ReadFirstPhases(ctx, tx, engine.store, []record.Issue{*issue}, gates, engine.FirstSteps())
		return err
	})
	read, ok := phases[key]
	if !ok {
		t.Fatalf("admission reads no first phase of %s, which stands at admitted under an open gate", key)
	}
	return read
}

// The phase admission reads that the first step of a run starts in (record.ReadFirstPhases) is the
// phase that step starts the run in (planFirstStep), since both take the plan by the one rule of
// that choice (record.ReadFirstPlan): with no plan the project's default steps, today's line and a
// project's own; the owner's plan of the run's own generation; the owner's plan of generation 0
// carried to a child; a plan only an earlier owner gave, passed over for the owner's of generation
// 0; and an issue whose group runs the default steps, whose owner's plan is passed over. Each row
// also names the phase both must reach, so a rule both read wrong fails it too.
//
// The control: a first step that takes the project's default steps without reading the plans in
// force (record.ReadFirstPlan), where admission reads the plan, fails each row whose plan is taken:
// the owner's plan of the run's own generation, the one of generation 0 carried to a child, and
// the owner's of generation 0 over an earlier owner's. The row of a group that runs the default
// steps gives a plan that is passed over, and wants planning whether or not the plans are read.
// The order of the rule's sources is record's first-plan test's to hold
// (TestFirstPlanTakesItsOwnGenerationThenTheNewestOwnersThenTheDefaultSteps).
func TestAdmissionReadsThePhaseTheFirstStepStartsIn(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, tc := range []struct {
		name   string
		engine func(t *testing.T) *Engine
		seed   func(t *testing.T, pool *pgxpool.Pool, engine *Engine) string
		want   phase.Phase
	}{
		{name: "no plan, today's line", engine: func(*testing.T) *Engine { return returnEngine() },
			seed: func(t *testing.T, pool *pgxpool.Pool, _ *Engine) string { return stepRoot(t, pool, phase.Admitted).Key },
			want: phase.Planning},
		{name: "no plan, the project's default_steps", engine: func(t *testing.T) *Engine { return engineRunningByDefault(t, "implementer", "reviewer") },
			seed: func(t *testing.T, pool *pgxpool.Pool, _ *Engine) string { return stepRoot(t, pool, phase.Admitted).Key },
			want: phase.Implementing},
		{name: "the owner's plan of the run's own generation", engine: func(*testing.T) *Engine { return returnEngine() },
			seed: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) string {
				root := stepRoot(t, pool, phase.Admitted)
				mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
					ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "tester", "reviewer"))))
				return root.Key
			},
			want: phase.Testing},
		{name: "the owner's plan of generation 0, carried to a child", engine: func(*testing.T) *Engine { return returnEngine() },
			seed: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) string {
				recordedAt(t, pool, "LEGION-208", "LEGION-208")
				mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID(child, 0, 1),
					ownersPlan(t, child, 0, 1, givenTask(t, "Build the widget.", "tester", "reviewer"))))
				recordedAt(t, pool, child, "LEGION-208")
				return child
			},
			want: phase.Testing},
		{name: "an earlier owner's plan of the run's generation passed over for the owner's of generation 0",
			engine: func(*testing.T) *Engine { return returnEngine() },
			seed: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) string {
				recordedAt(t, pool, child, "LEGION-208")
				mustTake(t, "the earlier owner's version 1", applyFacts(t, pool, engine)(planID(child, 1, 1),
					ownersPlan(t, child, 1, 1, givenTask(t, "Build the widget.", "tester", "reviewer"))))
				recordedAt(t, pool, child, child)
				given := ownersPlan(t, child, 0, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))
				given.GivenBy = subArchitect(t, child)
				mustTake(t, "the owner's version 2 at generation 0", applyFacts(t, pool, engine)(planID(child, 0, 2), given))
				return child
			},
			want: phase.Implementing},
		{name: "a group that runs the default steps passes the owner's plan over", engine: func(*testing.T) *Engine { return returnEngine() },
			seed: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) string {
				recordedAt(t, pool, "LEGION-208", "LEGION-208")
				mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID(child, 0, 1),
					ownersPlan(t, child, 0, 1, givenTask(t, "Build the widget.", "tester", "reviewer"))))
				recordedAt(t, pool, child, "LEGION-208")
				drawnInto(t, pool, child, "planning", "b", "default")
				return child
			},
			want: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := tc.engine(t)
			key := tc.seed(t, pool, engine)
			read := firstPhaseRead(t, pool, engine, key)
			firstStep(t, pool, engine, key)
			if started := issueOf(t, pool, engine, key).Phase; started != read || started != tc.want {
				t.Fatalf("admission read that %s's first step starts in %s, and the step started it in %s; want both %s", key, read, started, tc.want)
			}
		})
	}
}
