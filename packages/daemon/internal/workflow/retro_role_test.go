package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// coderToken is the claim token of the agent coder of key, the agent of its step coder.
func coderToken(t *testing.T, key string) claim.Token {
	t.Helper()
	return claim.Token(treeRoleToken(t, key, "coder"))
}

// coderCheckerAtStep2 is the root standing at step 2 of `coder checker`, coder of the type
// implementation and checker of the type testing, its checker's report of pass on the checker's
// row, with heldParentChild beneath it in implementing where child is true. Its run was seeded at
// its step, so no start of it wrote a row of run_retros, and its task walks the line of a run with
// none: its retro, then its merge (Walk.RetroBesideMerge false). The line of the retro beside the
// merge keeps its own tests (retro_beside_merge_test.go, retro_hold_test.go).
func coderCheckerAtStep2(t *testing.T, pool *pgxpool.Pool, child bool) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Step)
	if child {
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	}
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"coder": "implementation", "checker": "testing"}, "coder", "checker")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "checker-claim", HandoffCommit: stepHead, Verdict: "pass",
		StepTask: "a", StepPlace: 2})
	return root
}

// assertRetroStartsCoder fails unless key's retro started the agent coder alone: one start of the
// role coder in retro, the retro's stored run naming the coder's claim with an entry, as the coder's
// work, and no start of the implementer in retro. It answers the retro's run.
func assertRetroStartsCoder(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) record.Run {
	t.Helper()
	if starts := startsIn(t, pool, key, "coder", phase.Retro); len(starts) != 1 {
		t.Fatalf("the retro of %s wrote %d starts of the coder, want one", key, len(starts))
	}
	if starts := startsIn(t, pool, key, claim.RoleImplementer, phase.Retro); len(starts) != 0 {
		t.Fatalf("the retro of %s wrote %d starts of the implementer, want none: its agent is the coder", key, len(starts))
	}
	run := featureRun(t, pool, engine, key, "a", 0)
	if run.Claim != coderToken(t, key) || run.Role != "coder" || run.Kept.Role != "coder" || run.Entry.Entry == 0 {
		t.Fatalf("the retro's run of %s = %+v, want the coder's claim %s as the coder, with an entry", key, run, coderToken(t, key))
	}
	return run
}

// The retro of a task is run by the agent of its last step of the type implementation, as that
// step's role (record.PlaceWorker): in `coder checker`, coder of the type implementation, the
// checker's pass starts the coder's retro under the coder's own claim, and no implementer; the
// coder's completion at the retro, with its rating, ends the retro and moves the issue to the
// merge of its pull request; and a parent held before its retro for a child starts the coder's
// retro once the child leaves. The controls: the retro read as the implementer's starts the
// implementer, and a completion judged by the role of the phase retro alone leaves the coder's
// completion a report of a phase it left, the issue at its retro.
func TestTheRetroRunsAsTheRoleOfItsAgent(t *testing.T) {
	t.Parallel()

	t.Run("the pass into the retro starts the coder", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := coderEngine()
		root := coderCheckerAtStep2(t, pool, false)
		move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		assertRetroStartsCoder(t, pool, engine, root.Key)
	})

	t.Run("the coder's completion ends the retro", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := coderEngine()
		root := coderCheckerAtStep2(t, pool, false)
		move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
		run := assertRetroStartsCoder(t, pool, engine, root.Key)
		fact := intake.HandoffComplete{Generation: run.Ref.Generation(), Issue: root.Key, Task: "a", Role: "coder", Claim: run.Claim,
			Summary: "retro done", Commit: stepHead, Entry: run.Entry.Entry, PlanRating: &record.PlanRating{Rating: 4, Reason: "the steps fit the work"}}
		if result := applyFacts(t, pool, engine)("coder-retro", fact); result.Refusal != nil {
			t.Fatalf("the coder's completion of the retro was refused: %+v", result.Refusal)
		}
		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Merging {
			t.Fatalf("%s after the coder's completion of its retro stands in %s, want merging", root.Key, got.Phase)
		}
	})

	t.Run("a held retro starts the coder once the child leaves", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := coderEngine()
		root := coderCheckerAtStep2(t, pool, true)
		move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
		if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
			t.Fatalf("%s after the checker's pass stands in %s with hold %+v, want held before its retro for its children", root.Key, held.Phase, held.Hold)
		}
		childLeavesDone(t, pool, engine)
		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		assertRetroStartsCoder(t, pool, engine, root.Key)
	})
}

// A report of the retro that lands after the issue moved on without it is of the retro, whichever
// role's agent did the retro: in `coder checker`, coder of the type implementation, the coder's
// report of its retro, landing once the issue stands at its merge, is judged as a report of the
// retro the coder left, as the implementer's is. It ends no retro: carrying a rating it is refused
// PLAN_RATING_UNEXPECTED, naming the retro, and without one it is recorded on the coder's row and
// moves nothing, the issue still at its merge. The control is the phase alone, which reads the
// coder's report as one of a step.
func TestALateReportOfTheRetroOfARoleOfTheDeploymentIsOfTheRetro(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := coderEngine()
	root := coderCheckerAtStep2(t, pool, false)
	move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
	run := assertRetroStartsCoder(t, pool, engine, root.Key)
	coder := seedPhaseWorker(t, pool, root.Key, "coder", "")
	if coder != run.Claim {
		t.Fatalf("the coder's claim is %s and its retro's run names %s: this test proves nothing", coder, run.Claim)
	}
	move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	if row := roleRowOf(t, pool, engine, root.Key, "coder"); row.Completed() {
		t.Fatalf("the coder's row before its late report = %+v, want no completion recorded: this test proves nothing", row)
	}
	apply := applyFacts(t, pool, engine)
	late := intake.HandoffComplete{Generation: run.Ref.Generation(), Issue: root.Key, Task: "a", Role: "coder", Claim: coder, Summary: "retro done",
		Commit: stepHead, Entry: run.Entry.Entry}

	rated := late
	rated.PlanRating = &record.PlanRating{Rating: 4, Reason: "the steps fit the work"}
	result := apply("late-rated", rated)
	if want := intake.PlanRatingUnexpected(fmt.Sprintf("this completion of phase %s of %s", phase.Retro, root.Key)); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the coder's rated report after its retro = %+v, want %+v, naming the retro it left", result.Refusal, want)
	}
	if result := apply("late", late); result.Refusal != nil {
		t.Fatalf("the coder's report after its retro = %+v, want it taken", result.Refusal)
	}
	if row := roleRowOf(t, pool, engine, root.Key, "coder"); !row.Completed() || row.HandoffCommit != stepHead {
		t.Fatalf("the coder's row after its late report = %+v, want the report recorded at %s", row, stepHead)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
}

// A retro held for a child names the role of the agent that does it (record.PlaceWorker): in
// `coder checker`, coder of the type implementation, the checker's pass while heldParentChild is in
// the workflow holds the root before its retro, and its one retro-held notice names the coder at
// the retro, not the implementer, whose work the hold does not keep.
func TestARetroHeldNoticeNamesTheRoleOfTheRetrosAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := coderEngine()
	root := coderCheckerAtStep2(t, pool, true)
	move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
	if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
		t.Fatalf("%s after the checker's pass stands in %s with hold %+v, want held before its retro for its children", root.Key, held.Phase, held.Hold)
	}
	if notices := noticesOf(t, pool, root.Key, "retro-held"); len(notices) != 1 || notices[0].Role != "coder" || notices[0].Phase != phase.Retro {
		t.Fatalf("the retro-held notices = %+v, want one of the retro naming coder, the role of the retro's agent", notices)
	}
}
