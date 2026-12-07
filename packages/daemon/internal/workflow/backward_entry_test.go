package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A phase worker's move back is the decision of a turn on the task of the entry its claim serves,
// which the route reads and the move carries (intake.BackwardMove.PhaseEntry), and the workflow
// judges it on the run of the requester's entry under the fact's lock (entryRunOn). Here the
// tester took the task of entry `first` at step 2 of `implementer tester`; a move back the tester
// did not make sent the work back while that turn ran, and the implementer's completion entered
// step 2 again on entry `second`. The tester's move back of entry `first` is refused
// BACKWARD_REFUSED, and the task stays at step 2 with the tester's entry as it stood. The
// controls: the same move of entry `second`, and a move that names no entry (the architect's, or
// a claim that serves none), each send the task back to implementing.
func TestAMoveBackOfAnEntryRaisedSinceMovesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		entry func(first, second int64) int64
		moves bool
	}{
		{"the tester's move of the entry the earlier move back left", func(first, _ int64) int64 { return first }, false},
		{"the control: the tester's move of the entry that stands", func(_, second int64) int64 { return second }, true},
		{"the control: a move that names no entry", func(int64, int64) int64 { return 0 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			first := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry

			// A move back the tester did not make, while its turn of entry `first` still runs; then
			// the implementer's fix enters step 2 again.
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2")
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			second := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester)
			if second.Entry.Entry <= first {
				t.Fatalf("the tester stands on entry %d after the re-entry, want one above %d", second.Entry.Entry, first)
			}

			entry := tc.entry(first, second.Entry.Entry)
			result := applyFacts(t, pool, engine)("tester-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleTester, To: phase.Implementing,
				Reason: "the build is broken", PhaseEntry: entry})
			if tc.moves {
				if result.Refusal != nil {
					t.Fatalf("the tester's move back of entry %d, with entry %d standing, was refused: %+v", entry, second.Entry.Entry, result.Refusal)
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
				return
			}
			if refusalCode(result) != "BACKWARD_REFUSED" {
				t.Fatalf("the tester's move back of entry %d, with entry %d standing: refusal %+v; want BACKWARD_REFUSED",
					entry, second.Entry.Entry, result.Refusal)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			if after := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester); after.Entry.Entry != second.Entry.Entry || after.Entry.Task != second.Entry.Task {
				t.Fatalf("the refused move left the tester's entry on %d with the task %q, want entry %d with %q",
					after.Entry.Entry, after.Entry.Task, second.Entry.Entry, second.Entry.Task)
			}
		})
	}
}

// Two claims of one issue can hold the tester's role: key a's agent, `…-implementer`, which the
// tester's phases row names on step 2, and the tester's own claim. A move back is the step's
// worker's decision (intake.BackwardMove.By on a phase worker's move): the tester's own claim
// asking one is refused BACKWARD_REFUSED, unspent, and the task stays at step 2. Key a's agent's
// move, and a move that names no claim (from a route before the claim was carried), send the
// task back to implementing.
func TestOnlyTheStepsWorkerMovesItsIssueBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		by    func(keyed, own claim.Token) claim.Token
		moves bool
	}{
		{"the tester's own claim, which works no step", func(_, own claim.Token) claim.Token { return own }, false},
		{"key a's agent, the step's worker", func(keyed, _ claim.Token) claim.Token { return keyed }, true},
		{"a move that names no claim", func(claim.Token, claim.Token) claim.Token { return "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			keyed := wakeTokenOf(t, root.Key, claim.RoleImplementer)
			own := wakeTokenOf(t, root.Key, claim.RoleTester)
			if _, err := pool.Exec(t.Context(), "update phases set claim = $1 where issue = $2 and role = 'tester'", string(keyed), root.Key); err != nil {
				t.Fatalf("name key a's agent on the tester's step: %v", err)
			}

			by := tc.by(keyed, own)
			result := applyFacts(t, pool, engine)("tester-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleTester, To: phase.Implementing,
				Reason: "the build is broken", By: by})
			if tc.moves {
				if result.Refusal != nil {
					t.Fatalf("the move back by %q was refused: %+v", by, result.Refusal)
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
				return
			}
			if refusalCode(result) != "BACKWARD_REFUSED" || !result.Unspent {
				t.Fatalf("the move back by %s: refusal %+v, unspent %t; want BACKWARD_REFUSED, unspent", by, result.Refusal, result.Unspent)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		})
	}
}
