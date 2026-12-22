package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move decided on an older run entry cannot send the task's newer work back. The same fence
// applies to the built-in tester and to a role of the issue's plan running as phase.Step.
func TestAMoveBackOfAnEntryRaisedSinceMovesNothing(t *testing.T) {
	t.Parallel()
	type entryCase struct {
		name  string
		entry func(first, second int64) int64
		moves bool
	}
	for _, roleCase := range []struct {
		name     string
		engine   func() *Engine
		role     claim.Role
		phase    phase.Phase
		stepType string
		cases    []entryCase
	}{
		{
			name:   "built-in role",
			engine: returnEngine,
			role:   claim.RoleTester,
			phase:  phase.Testing,
			cases: []entryCase{
				{"the tester's move of the entry the earlier move back left", func(first, _ int64) int64 { return first }, false},
				{"the control: the tester's move of the entry that stands", func(_, second int64) int64 { return second }, true},
				{"the control: a move that names no entry", func(int64, int64) int64 { return 0 }, true},
			},
		},
		{
			name:     "role of the plan",
			engine:   returnEngine,
			role:     "checker",
			phase:    phase.Step,
			stepType: "testing",
			cases: []entryCase{
				{"the checker's move of the entry the earlier move back left", func(first, _ int64) int64 { return first }, false},
				{"the control: the checker's move of the entry that stands", func(_, second int64) int64 { return second }, true},
			},
		},
	} {
		t.Run(roleCase.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range roleCase.cases {
				t.Run(tc.name, func(t *testing.T) {
					pool := migratedPool(t)
					engine := roleCase.engine()
					root := stepRoot(t, pool, phase.Admitted)
					seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(roleCase.role))
					if roleCase.stepType != "" {
						if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and task = 'a' and position = 2", root.Key, roleCase.stepType); err != nil {
							t.Fatalf("store the type of %s: %v", roleCase.role, err)
						}
					}
					move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
					stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
					assertWalksAt(t, pool, engine, root.Key, roleCase.phase, stepPlace(2))
					first := roleEntryOf(t, pool, engine, root.Key, roleCase.role).Entry.Entry

					move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
					stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2", stepRootHead)
					assertWalksAt(t, pool, engine, root.Key, roleCase.phase, stepPlace(2))
					second := roleEntryOf(t, pool, engine, root.Key, roleCase.role)
					if second.Entry.Entry <= first {
						t.Fatalf("the %s stands on entry %d after the re-entry, want one above %d", roleCase.role, second.Entry.Entry, first)
					}

					entry := tc.entry(first, second.Entry.Entry)
					result := applyFacts(t, pool, engine)(string(roleCase.role)+"-back", intake.BackwardMove{Issue: root.Key, Requester: roleCase.role, To: phase.Implementing,
						Reason: "the build is broken", PhaseEntry: entry})
					if tc.moves {
						if result.Refusal != nil {
							t.Fatalf("the %s's move back of entry %d, with entry %d standing, was refused: %+v", roleCase.role, entry, second.Entry.Entry, result.Refusal)
						}
						assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
						return
					}
					if refusalCode(result) != "BACKWARD_REFUSED" {
						t.Fatalf("the %s's move back of entry %d, with entry %d standing: refusal %+v; want BACKWARD_REFUSED",
							roleCase.role, entry, second.Entry.Entry, result.Refusal)
					}
					assertWalksAt(t, pool, engine, root.Key, roleCase.phase, stepPlace(2))
					if after := roleEntryOf(t, pool, engine, root.Key, roleCase.role); after.Entry.Entry != second.Entry.Entry || after.Entry.Task != second.Entry.Task {
						t.Fatalf("the refused move left the %s's run on entry %d with the task %q, want entry %d with %q",
							roleCase.role, after.Entry.Entry, after.Entry.Task, second.Entry.Entry, second.Entry.Task)
					}
				})
			}
		})
	}
}

// Two claims of one issue can hold the tester's role: key a's agent, `…-implementer`, which the
// tester's open run names on step 2, and the tester's own claim. A move back is the step's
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
			stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			keyed := wakeTokenOf(t, root.Key, claim.RoleImplementer)
			own := wakeTokenOf(t, root.Key, claim.RoleTester)
			nameClaimOnRoleRuns(t, pool, root.Key, claim.RoleTester, string(keyed))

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
