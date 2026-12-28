package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func firedAt(t *testing.T, pool *pgxpool.Pool, hook string) []int {
	t.Helper()
	counts := []int{}
	for _, prompt := range hookPrompts(t, pool) {
		if prompt.Hook == hook {
			counts = append(counts, prompt.Count)
		}
	}
	return counts
}

func TestAHookFiresOnTheMovesItSelects(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(
		Hook{Name: "every-move", On: HookEventWorkBack, Every: 5,
			Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar},
		Hook{Name: "review-loop", On: HookEventWorkBack, Moves: []string{"reviewing-implementing"}, Every: 3,
			Roles: []claim.Role{claim.RoleReviewer}, Prompt: readTheThreads})
	seedWorkBackIssue(t, pool, headOne)

	for _, step := range []struct {
		moved                 string
		drive                 func()
		everyMove, reviewLoop []int
	}{
		{
			moved: "a tester's fail, the 1st move back and the 1st of any kind",
			drive: func() { testerFails(t, pool, engine, "1") },
		},
		{
			moved: "a review's request for changes, the 2nd move back and the 1st the review-loop hook counts",
			drive: func() { reviewerRequestsChanges(t, pool, engine, "1", headOne) },
		},
		{
			moved: "a review's request for changes, the 3rd move back and the 2nd the review-loop hook counts",
			drive: func() { reviewerRequestsChanges(t, pool, engine, "2", headOne) },
		},
		{
			moved:      "a review's request for changes, the 4th move back and the 3rd the review-loop hook counts",
			drive:      func() { reviewerRequestsChanges(t, pool, engine, "3", headOne) },
			reviewLoop: []int{3},
		},
		{
			moved:      "the architect's own move back to the implementer, the 5th move back and the 3rd the review-loop hook counts",
			drive:      func() { architectMovesBack(t, pool, engine, phase.Implementing) },
			everyMove:  []int{5},
			reviewLoop: []int{3},
		},
		{
			moved: "a review's request for changes at a conflicting head, the 6th move back and the 4th review",
			drive: func() {
				marksConflicting(t, pool, engine, headOne)
				reviewerRequestsChanges(t, pool, engine, "conflict", headOne)
			},
			everyMove:  []int{5},
			reviewLoop: []int{3},
		},
		{
			moved:      "a review's request for changes, the 7th move back and the 5th review",
			drive:      func() { reviewerRequestsChanges(t, pool, engine, "4", headOne) },
			everyMove:  []int{5},
			reviewLoop: []int{3},
		},
		{
			moved:      "a review's request for changes, the 8th move back and the 6th review",
			drive:      func() { reviewerRequestsChanges(t, pool, engine, "5", headOne) },
			everyMove:  []int{5},
			reviewLoop: []int{3, 6},
		},
		{
			moved:      "a review's request for changes, the 9th move back and the 7th review",
			drive:      func() { reviewerRequestsChanges(t, pool, engine, "6", headOne) },
			everyMove:  []int{5},
			reviewLoop: []int{3, 6},
		},
		{
			moved:      "the architect's move back to the plan, the 10th move back and the 7th review",
			drive:      func() { architectMovesBack(t, pool, engine, phase.Planning) },
			everyMove:  []int{5, 10},
			reviewLoop: []int{3, 6},
		},
		{
			moved:      "a tester's fail, the 11th move back and the 7th review",
			drive:      func() { testerFails(t, pool, engine, "3") },
			everyMove:  []int{5, 10},
			reviewLoop: []int{3, 6},
		},
	} {
		step.drive()
		if got := firedAt(t, pool, "every-move"); !slices.Equal(got, nonNil(step.everyMove)) {
			t.Fatalf("after %s, the every-move hook, which counts every move back and fires every 5, has fired at %v moves back, want %v",
				step.moved, got, nonNil(step.everyMove))
		}
		if got := firedAt(t, pool, "review-loop"); !slices.Equal(got, nonNil(step.reviewLoop)) {
			t.Fatalf("after %s, the review-loop hook, which counts the reviewing-implementing move alone and fires every 3, has fired at %v moves back, want %v",
				step.moved, got, nonNil(step.reviewLoop))
		}
	}

	moves := backwardMoves(t, pool)
	counted := 0
	for _, count := range moves {
		counted += count
	}
	if counted != 11 || moves["reviewing-implementing"] != 7 {
		t.Fatalf("the issue counts %d moves back of which %d reviews, want 11 and 7; the whole count is %v",
			counted, moves["reviewing-implementing"], moves)
	}
	var prompts int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = 'hook_prompt'").Scan(&prompts); err != nil {
		t.Fatalf("count the role messages the firings wrote: %v", err)
	}
	if prompts != 4 {
		t.Fatalf("the firings wrote %d role messages, want 4: two firings of each hook, each hook naming one role", prompts)
	}
}

func nonNil(counts []int) []int {
	if counts == nil {
		return []int{}
	}
	return counts
}
