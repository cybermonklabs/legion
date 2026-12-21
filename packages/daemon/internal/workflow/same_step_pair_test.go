package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A step that runs again at its own place counts that return as the pair of its phase with itself
// (phase.SameStepPhases; LEGION 2026-12-21 17:53Z), as every other return counts its pair, so the
// work_back hook counts it at its own cadence: here a hook of every: 2. A reviewer that requests
// changes twice, with no step of the type implementation before it, runs its review again each
// time (the engine's review round, the transition of TriggerReviewRejected), and the hook prompts
// the reviewer at the second return, whether it names reviewing-reviewing or selects any move. The
// task keeps running at its review: nothing stops it or holds its issue.
func TestARepeatedReviewerRejectionWithNoImplementationStepFiresTheWorkBackHook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moves []string
	}{
		{"the hook names reviewing-reviewing", []string{"reviewing-reviewing"}},
		{"the hook selects any move", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := reviewerRejection(t, true)
			engine.cfg.Hooks = []Hook{sameStepHook(tc.moves, 2, claim.RoleReviewer)}

			reviewRequestsChanges(t, pool, engine, root.Key)
			if prompts := hookPrompts(t, pool); len(prompts) != 0 {
				t.Fatalf("the first rejection prompted %+v, want nothing before the hook's second return", prompts)
			}
			reviewRequestsChanges(t, pool, engine, root.Key)

			assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(3))
			assertSameStepCounted(t, pool, engine, root.Key, phase.Reviewing)
			assertSameStepPrompt(t, pool, claim.RoleReviewer, phase.Reviewing)
			assertNoStop(t, pool, root.Key)
		})
	}
}

// The control: the same two rejections under a hook whose moves do not name reviewing-reviewing
// prompt nobody, though the hook fires on every return it selects, and the task keeps running at
// its review.
func TestARepeatedReviewerRejectionDoesNotFireAHookOnOtherMoves(t *testing.T) {
	t.Parallel()
	pool, engine, root := reviewerRejection(t, true)
	engine.cfg.Hooks = []Hook{sameStepHook([]string{"reviewing-implementing"}, 1, claim.RoleReviewer)}

	reviewRequestsChanges(t, pool, engine, root.Key)
	reviewRequestsChanges(t, pool, engine, root.Key)

	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(3))
	if prompts := hookPrompts(t, pool); len(prompts) != 0 {
		t.Fatalf("two rejections prompted %+v, want nothing: the hook selects reviewing-implementing alone", prompts)
	}
	assertNoStop(t, pool, root.Key)
}

// The tester's path through the workflow core (its returnPlace, whose return the adapter's Save
// counts through the same recordPass): a tester's fail with no step of the type implementation
// before it runs testing again at its own place and counts testing-testing, so a hook on that pair
// of every: 2 prompts the tester at its second fail, and the task keeps running at its test.
func TestARepeatedTesterFailWithNoImplementationStepFiresTheWorkBackHook(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	engine.cfg.Hooks = []Hook{sameStepHook([]string{"testing-testing"}, 2, claim.RoleTester)}
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
	// The type is forged, as reviewerRejection forges it: no step before the tester is of the type
	// implementation, so its fail has no step to return the work to.
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
		t.Fatalf("store the implementer step's type as review: %v", err)
	}

	for fail := 1; fail <= 2; fail++ {
		tester := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester)
		applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Issue: root.Key, Generation: root.Generation,
			Task: "a", Role: claim.RoleTester, Claim: tester.Claim, Entry: tester.Entry.Entry, Commit: "head",
			Verdict: "fail", Summary: "the widget does not render", HandoffRecord: fmt.Sprintf("test-%d", fail), HandoffVersion: 1})
		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		if prompts := hookPrompts(t, pool); fail == 1 && len(prompts) != 0 {
			t.Fatalf("the first fail prompted %+v, want nothing before the hook's second return", prompts)
		}
	}

	assertSameStepCounted(t, pool, engine, root.Key, phase.Testing)
	assertSameStepPrompt(t, pool, claim.RoleTester, phase.Testing)
	assertNoStop(t, pool, root.Key)
}

// sameStepHook is a work_back hook of every on moves (none selects any move) that prompts role.
func sameStepHook(moves []string, every int, role claim.Role) Hook {
	return Hook{Name: "same-step", On: HookEventWorkBack, Every: every, Moves: moves, Roles: []claim.Role{role},
		Prompt: "Read why the step failed again before you run it."}
}

// assertSameStepCounted fails unless key's task counts two returns, both the pair of at with itself.
func assertSameStepCounted(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, at phase.Phase) {
	t.Helper()
	pair := phase.Pair(at, at)
	if counts := taskOf(t, pool, engine, key).Counts; counts.Pass != 2 || counts.BackwardMoves[pair] != 2 || len(counts.BackwardMoves) != 1 {
		t.Fatalf("the task counts %+v after two returns to its own step, want two passes and %s 2 alone", counts, pair)
	}
}

// assertSameStepPrompt fails unless the one hook prompt written is the same-step hook's to role, of
// the move of at to itself at its second count.
func assertSameStepPrompt(t *testing.T, pool *pgxpool.Pool, role claim.Role, at phase.Phase) {
	t.Helper()
	pair := phase.Pair(at, at)
	prompts := hookPrompts(t, pool)
	if len(prompts) != 1 || prompts[0].Hook != "same-step" || prompts[0].Role != role || prompts[0].From != at || prompts[0].To != at ||
		prompts[0].Count != 2 || prompts[0].Counts[pair] != 2 {
		t.Fatalf("the hook prompts = %+v, want the same-step hook's one prompt to the %s, of %s at its second count", prompts, role, pair)
	}
}
