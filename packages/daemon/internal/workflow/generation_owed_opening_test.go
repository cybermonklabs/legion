package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each path starts a fresh generation, not a carry of the task's current step.
// An owe made by the old generation must therefore be withdrawn by that fact's
// opening, rather than becoming invisible when the loader reads the new one.
func TestGenerationOpeningWithdrawsOldStepOwe(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		child bool
		open  func(context.Context, pgx.Tx, *Engine, record.Issue, record.Issue) error
	}{
		{name: "next change", open: func(ctx context.Context, tx pgx.Tx, e *Engine, issue, root record.Issue) error {
			_, err := e.StartNextChange(ctx, tx, issue, nil, ChangeInPlace(issue))
			return err
		}},
		{name: "child re-entry", child: true, open: func(ctx context.Context, tx pgx.Tx, e *Engine, issue, root record.Issue) error {
			fact := RecordedFact(issue)
			fact.Status = "todo"
			return e.ReenterChild(ctx, tx, issue, fact)
		}},
		{name: "adoption", open: func(ctx context.Context, tx pgx.Tx, e *Engine, issue, root record.Issue) error {
			issue.Status = "todo"
			return e.moveIntoTree(ctx, tx, issue, root, intake.AdoptedChild{Issue: issue.Key, Parent: root.Key})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRootOf(t, pool, "LEGION-300", phase.Implementing)
			seedAt(t, pool, root, phase.Implementing)
			issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "subject", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "U", LastDispatchSeq: 1}
			if tc.child {
				parent := root.Key
				issue.Tree, issue.Parent = root.Tree, &parent
			}
			seedAt(t, pool, issue, phase.Admitted)
			if !tc.child {
				seedTreeLifecycle(t, pool, issue.Key)
			}
			firstStep(t, pool, engine, issue.Key)
			var episode int64
			if err := pool.QueryRow(t.Context(), `select episode from core_live_obligations where core='workflow' and kind='step' and issue=$1 and generation=1 order by episode limit 1`, issue.Key).Scan(&episode); err != nil {
				t.Fatalf("the first step owes its start: %v", err)
			}
			before := storedIssue(t, pool, issue.Key)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return tc.open(ctx, tx, engine, before, root)
			})
			after := storedIssue(t, pool, issue.Key)
			if after.Generation != 2 {
				t.Fatalf("after %s generation = %d, want 2", tc.name, after.Generation)
			}
			var remaining int
			if err := pool.QueryRow(t.Context(), `select count(*) from core_live_obligations where core='workflow' and kind='step' and issue=$1 and episode=$2`, issue.Key, episode).Scan(&remaining); err != nil {
				t.Fatal(err)
			}
			if remaining != 0 {
				t.Fatalf("after %s the generation-1 owe episode %d remains open; want it withdrawn", tc.name, episode)
			}
		})
	}
}

// An opening outside a fact cannot discover the generation it must carry.
// It must refuse instead of silently leaving the old obligations invisible.
func TestOpenGenerationRequiresAFact(t *testing.T) {
	t.Parallel()
	e := stepEngine(nil)
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{name: "outside a fact", ctx: context.Background()},
		{name: "no generation opened", ctx: e.OpenFact(context.Background())},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := e.OpenGeneration(tc.ctx, nil, "LEGION-208"); err == nil {
				t.Fatal("opening without a recorded generation succeeded; want an error")
			}
		})
	}
}
