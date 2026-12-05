package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// ownLifecycle is key's own lifecycle as issue_lifecycles holds it, and whether it has a row.
func ownLifecycle(t *testing.T, pool *pgxpool.Pool, key string) (treelifecycle.Lifecycle, bool) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	var lifecycles map[string]treelifecycle.Lifecycle
	seedRecord(t, pool, func(tx pgx.Tx) error {
		lifecycles, err = record.NewStore().IssueLifecycles(t.Context(), tx, project, []string{key})
		return err
	})
	lifecycle, found := lifecycles[key]
	return lifecycle, found
}

// A parent that stands at admitted while its child's first phase starts never starts a phase of
// its own, so admission never opens its own lifecycle; its run starts all the same, and a person's
// done owes that run its retro. The claim of the retro's agent binds the parent's own lifecycle
// (R17 of dispatch://INFRA-3320), so the close opens it under the workflow's authority, in the
// transaction that queues the start of that agent: the outbox can create the claim of that start.
func TestTheRetroAfterTheCloseOfAParentThatNeverStartedOpensItsOwnLifecycle(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 0)
	r.member(t, "LEGION-210", "LEGION-209", phase.Admitted, 44)
	r.runTo(t, "LEGION-210", phase.Planning)
	issueStandsIn(t, r.pool, "LEGION-209", phase.Admitted)
	if lifecycle, found := ownLifecycle(t, r.pool, "LEGION-209"); found {
		t.Fatalf("the parent's own lifecycle before its close = %+v, want none: it never started a phase of its own", lifecycle)
	}

	mark := r.mark(t)
	r.person(t, "LEGION-209", "done")
	leftIn(t, r.pool, "LEGION-209", "done", phase.Admitted)
	assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
	lifecycle, found := ownLifecycle(t, r.pool, "LEGION-209")
	if !found || lifecycle.Epoch != 1 || lifecycle.Authority != treelifecycle.AuthorityWorkflow || lifecycle.CleanupStarted {
		t.Fatalf("the parent's own lifecycle after its close = %+v (found %t), want it open at epoch 1 under the workflow's authority, its cleanup not started",
			lifecycle, found)
	}
}

// treeAnswersOf is every experiment answer key holds (record.Store.AssignmentsFor), by experiment.
func treeAnswersOf(t *testing.T, pool *pgxpool.Pool, key string) map[string]record.Assignment {
	t.Helper()
	var held map[string][]record.Assignment
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		held, err = record.NewStore().AssignmentsFor(t.Context(), tx, []string{key})
		return err
	})
	answers := make(map[string]record.Assignment, len(held[key]))
	for _, row := range held[key] {
		answers[row.Experiment] = row
	}
	return answers
}

// An issue's tree-unit experiments are settled once, in the transaction that first creates its
// own lifecycle row (treelifecycle.Lifecycle.Created), and no later start creates that row again.
// So the retro after the close of a parent that never started, whose open creates the row, settles
// them there, over the Dispatch chain the close read, as admission's first start would have: the
// experiment the root above it holds is carried from the root, and the one no issue above it holds
// is drawn for the parent.
func TestTheRetroThatCreatesAParentsLifecycleSettlesItsTreeExperiments(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.engine.cfg.Experiments = []config.Experiment{
		{Name: "review-depth", Mode: config.ExperimentOn, Unit: config.ExperimentTree, OnVariant: "deep",
			Variants: []config.Variant{{Name: "deep", Weight: 1}, {Name: "shallow", Weight: 1}}},
		{Name: "plan-length", Mode: config.ExperimentOn, Unit: config.ExperimentTree, OnVariant: "long",
			Variants: []config.Variant{{Name: "long", Weight: 1}, {Name: "short", Weight: 1}}},
	}
	r.root(t, phase.Implementing)
	rootDrawn := retroOpened.Add(-time.Hour)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutAssignments(t.Context(), tx, "LEGION-208", []record.Assignment{{Experiment: "review-depth",
			Unit: string(config.ExperimentTree), Variant: "shallow", Mode: string(config.ExperimentOn), DrawnAt: &rootDrawn}})
		return err
	})
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 0)
	r.member(t, "LEGION-210", "LEGION-209", phase.Admitted, 44)
	r.runTo(t, "LEGION-210", phase.Planning)
	if held := treeAnswersOf(t, r.pool, "LEGION-209"); len(held) != 0 {
		t.Fatalf("the parent's answers before its close = %+v, want none: nothing created its own lifecycle row", held)
	}

	r.person(t, "LEGION-209", "done")
	if _, found := ownLifecycle(t, r.pool, "LEGION-209"); !found {
		t.Fatal("the parent's close created no lifecycle row of its own")
	}
	held := treeAnswersOf(t, r.pool, "LEGION-209")
	if len(held) != 2 {
		t.Fatalf("the parent's answers after its close = %+v, want one for each of the 2 declared tree-unit experiments", held)
	}
	if carried := held["review-depth"]; !carried.Carried || carried.Unit != string(config.ExperimentTree) || carried.Variant != "shallow" ||
		carried.DrawnAt == nil || !carried.DrawnAt.Equal(rootDrawn) {
		t.Fatalf("the parent's review-depth answer = %+v, want the root's shallow, drawn at %s, carried", carried, rootDrawn)
	}
	if own := held["plan-length"]; own.Carried || own.Unit != string(config.ExperimentTree) || own.Variant != "long" ||
		own.Mode != string(config.ExperimentOn) || own.DrawnAt == nil || !own.DrawnAt.Equal(retroOpened) {
		t.Fatalf("the parent's plan-length answer = %+v, want its own draw long under on, at the close's %s", own, retroOpened)
	}
}
