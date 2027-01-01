package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
	if _, err := pool.Exec(t.Context(), "update retained_roles set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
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

func sameStepHook(moves []string, every int, role claim.Role) Hook {
	return Hook{Name: "same-step", On: HookEventWorkBack, Every: every, Moves: moves, Roles: []claim.Role{role},
		Prompt: "Read why the step failed again before you run it."}
}

func assertSameStepCounted(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, at phase.Phase) {
	t.Helper()
	pair := phase.Pair(at, at)
	if counts := taskOf(t, pool, engine, key).Counts; counts.Pass != 2 || counts.BackwardMoves[pair] != 2 || len(counts.BackwardMoves) != 1 {
		t.Fatalf("the task counts %+v after two returns to its own step, want two passes and %s 2 alone", counts, pair)
	}
}

func assertSameStepPrompt(t *testing.T, pool *pgxpool.Pool, role claim.Role, at phase.Phase) {
	t.Helper()
	pair := phase.Pair(at, at)
	prompts := hookPrompts(t, pool)
	if len(prompts) != 1 || prompts[0].Hook != "same-step" || prompts[0].Role != role || prompts[0].From != at || prompts[0].To != at ||
		prompts[0].Count != 2 || prompts[0].Counts[pair] != 2 {
		t.Fatalf("the hook prompts = %+v, want the same-step hook's one prompt to the %s, of %s at its second count", prompts, role, pair)
	}
}
