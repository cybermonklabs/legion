package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// bWorkerLost is the failure of b's implementer's claim in seedSinks' plan, at its attempt of start
// row 41: the claim of b's open run at entry 1, an agent of its own (implementer-2).
func bWorkerLost(t *testing.T, root record.Issue) intake.ClaimFailed {
	t.Helper()
	return intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "implementer-2"),
		Reason: budgetRanOut, StartRow: 41}
}

// lostPoints is how many points of a lost worker the workflow core keeps on key's generation
// (workflowcore's lostWorkers: processed_events of source worker-lost).
func lostPoints(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) int {
	t.Helper()
	var points int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `select count(*) from processed_events where source = 'worker-lost' and starts_with(event_id, $1)`,
			fmt.Sprintf("%s:%d:", key, generation)).Scan(&points)
	})
	return points
}

// A lost worker of an issue held for its plan's unrecorded needs is the core's, and starts nothing
// while the hold stands. seedSinks' plan of two tasks with no needs (a done, b running at its
// implementer's step with its run open at entry 1), held by the boot; b's implementer's claim fails.
// The core counts the lost worker's point once, and a report again of the same attempt's failure (a
// boot's replay of it) is a repeat that tells the architect nothing again: one worker-died. The entry
// it owes again is sent to no claim while the issue stays held, through a boot during the hold too:
// a held issue starts no session. Before, the load of the lost worker was refused for the hold and
// read as taken: no point was counted, and the report again told the architect a second time.
//
// The control is the plan whose b needs a, which the hold does not hold: the same failure sends b's
// entry again at once, so the count of the implementer's starts sees a start where one is made.
func TestAWorkerLostOnAHeldIssueIsCountedAndStartsNothingWhileHeld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bNeeds []string
		held   bool
	}{
		{name: "held: a plan of two tasks with no needs", held: true},
		{name: "control: a plan whose b needs a", bNeeds: []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone, bNeeds: tc.bNeeds})
			apply := applyFacts(t, pool, engine)
			rebooted(t, pool)
			joinFactSpent(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1}))
			if tc.held {
				heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Implementing)
			} else if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
				t.Fatalf("the control's %s stands %s after the boot, want it not held", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			joinFactSpent(t, "b's implementer's failure", apply("b-implementer-failed", bWorkerLost(t, root)))
			joinFactSpent(t, "the same failure reported again", apply("b-implementer-failed-again", bWorkerLost(t, root)))
			if points := lostPoints(t, pool, root.Key, root.Generation); points != 1 {
				t.Fatalf("the core keeps %d points of b's lost implementer, want 1: the failure counted once, its report again a repeat (%s)",
					points, sinksSeen(t, pool, engine, root.Key))
			}
			if died := noticesOfKind(t, pool, root.Key, "worker-died"); len(died) != 1 {
				t.Fatalf("the architect was told %d worker-died notices of one failure reported twice, want 1: %+v", len(died), died)
			}
			want := 1
			if tc.held {
				want = 0
			}
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != want {
				t.Fatalf("the implementer's starts of %s after its failure = %+v, want %d (held %t)", root.Key, starts, want, tc.held)
			}
			if !tc.held {
				return
			}
			rebooted(t, pool)
			joinFactSpent(t, "a boot during the hold", apply("boot-held", intake.DaemonBooted{Boot: 2}))
			heldForSinks(t, pool, engine, root.Key, "after the failure and a boot", phase.Implementing)
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
				t.Fatalf("the implementer's starts of the held %s after a boot = %+v, want none until the version", root.Key, starts)
			}
		})
	}
}

// The version that ends the hold sends the entry the core owes again to the worker lost while the
// issue was held, once. seedSinks' held plan, b's implementer's claim failed while held (above);
// version 2 keeps a and b with no needs and adds c, needing a and b, and ends the hold: b's entry 1
// is sent again to its claim, carrying the core's owe, and a boot after the version sends it no
// second time. Before, nothing owed b a start: the lost worker's load was refused for the hold, and
// the version's start of the tasks the hold deferred (startDeferredSteps) passes over b, whose dead
// worker's run stands open, so b's step kept a dead run that no start would ever replace.
func TestTheVersionThatEndsTheHoldSendsTheEntryOfAWorkerLostWhileHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	apply := applyFacts(t, pool, engine)
	rebooted(t, pool)
	joinFactSpent(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1}))
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Implementing)
	joinFactSpent(t, "b's implementer's failure", apply("b-implementer-failed", bWorkerLost(t, root)))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the implementer's starts of the held %s after its failure = %+v, want none before the version", root.Key, starts)
	}
	mustTake(t, "the version that ends the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer"}), keyed(t, "b", "", []string{"implementer"}),
		keyed(t, "c", "", []string{"tester"}, "a", "b"))))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
		t.Fatalf("%s after the version stands %s, want the hold ended", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	sent := func(when string) {
		t.Helper()
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		if len(starts) != 1 || starts[0].Entry != 1 || starts[0].OwedEffect == 0 {
			t.Fatalf("the implementer's starts of %s %s = %+v, want b's entry 1 sent again once, carrying the core's owe (%s)",
				root.Key, when, starts, sinksSeen(t, pool, engine, root.Key))
		}
	}
	sent("after the version")
	rebooted(t, pool)
	joinFactSpent(t, "a boot after the version", apply("boot-2", intake.DaemonBooted{Boot: 2}))
	sent("after the version and a boot")
}
