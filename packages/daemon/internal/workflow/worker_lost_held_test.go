package workflow

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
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

// A lost worker of an issue held for its plan's unrecorded needs starts nothing while the hold
// stands, and the workflow core is told nothing of it then. seedSinks' plan of two tasks with no
// needs (a done, b running at its implementer's step with its run open at entry 1), held by the
// boot; b's implementer's claim fails. The hold keeps the failure once: the architect is told one
// worker-died, and a report again of the same attempt's failure (a boot's replay of it) is a repeat
// that tells nothing again. The core keeps no point of it and owes b nothing, so no step obligation
// of b stands while the hold does, and no entry is sent to a claim, through a boot during the hold
// too: a held issue starts no session. The version that ends the hold gives the failure to the core
// (TestTheVersionThatEndsTheHoldSendsTheEntryOfAWorkerLostWhileHeld). Before, the core counted the
// point while held and owed b's entry again with a step obligation, whose points fell due while
// nothing could send that entry; and before that, the load of the lost worker was refused for the
// hold and read as taken: no point was counted, and the report again told the architect a second
// time.
//
// The control is the plan whose b needs a, which the hold does not hold: the same failure is the
// core's at once, which counts its point and sends b's entry again, so the counts see a point and a
// start where one is made.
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
			want := 1
			if tc.held {
				want = 0
			}
			if points := lostPoints(t, pool, root.Key, root.Generation); points != want {
				t.Fatalf("the core keeps %d points of b's lost implementer, want %d (held %t): the core counts the failure once, at once where the issue is not held and at the version where it is (%s)",
					points, want, tc.held, sinksSeen(t, pool, engine, root.Key))
			}
			if died := noticesOfKind(t, pool, root.Key, "worker-died"); len(died) != 1 {
				t.Fatalf("the architect was told %d worker-died notices of one failure reported twice, want 1: %+v", len(died), died)
			}
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != want {
				t.Fatalf("the implementer's starts of %s after its failure = %+v, want %d (held %t)", root.Key, starts, want, tc.held)
			}
			if !tc.held {
				return
			}
			if open := obligationsOf(t, pool, root.Key, "b"); slices.Contains(open, coreworkflow.ObligationStep) {
				t.Fatalf("the open obligations of b of the held %s = %v, want no step obligation: the core owes nothing while the hold stands", root.Key, open)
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

// The version that ends the hold gives the workflow core the failure of the worker lost while the
// issue was held, which the core counts once and answers by sending b's entry again, once.
// seedSinks' held plan, b's implementer's claim failed while held (above); version 2 keeps a and b
// with no needs and adds c, needing a and b, and ends the hold: the core keeps one point of b's lost
// implementer, b's entry 1 is sent again to its claim, carrying the core's owe, and a boot after the
// version counts nothing again and sends it no second time. Before, nothing owed b a start: the lost
// worker's load was refused for the hold, and the version's start of the tasks the hold deferred
// (startDeferredSteps) passes over b, whose dead worker's run stands open, so b's step kept a dead
// run that no start would ever replace.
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
		keyed(t, "c", "", []string{"implementer", "tester"}, "a", "b"))))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
		t.Fatalf("%s after the version stands %s, want the hold ended", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	sent := func(when string) {
		t.Helper()
		if points := lostPoints(t, pool, root.Key, root.Generation); points != 1 {
			t.Fatalf("the core keeps %d points of b's lost implementer %s, want 1: the failure counted once (%s)", points, when,
				sinksSeen(t, pool, engine, root.Key))
		}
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

// sinksDuePoints runs, as the outbox's core-point lane does (internal/daemon's deliverCorePoint),
// each core_point row of key that is due at engine's clock, and answers each point the workflow
// core's runner applied, as "<obligation kind> <subject> <point>". A point of an issue the core
// holds (corerun.ErrPointHeld) is a wait, as the lane reads it: its row stays queued, and runs again
// once the hold ends. It lists again until no due row it can run is left.
func sinksDuePoints(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) []string {
	t.Helper()
	runner := workflowcore.Runner(corePool(pool), workflowcore.New(adapterStore(engine), engine)).WithClock(engine)
	var applied []string
	for {
		ran := false
		for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindCorePoint)) {
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindCorePoint, Issue: key, Payload: row.payload})
			if err != nil {
				t.Fatalf("decode the core_point row %d of %s: %v", row.id, key, err)
			}
			carried := payload.(record.CorePoint)
			if time.UnixMilli(carried.Due).After(engine.Now()) {
				continue
			}
			point, err := workflowcore.PointOf(key, carried)
			if err != nil {
				t.Fatalf("read the point of the core_point row %d of %s: %v", row.id, key, err)
			}
			delivered, err := runner.DeliverPoint(t.Context(), point)
			if errors.Is(err, corerun.ErrPointHeld) {
				continue
			}
			if err != nil {
				t.Fatalf("deliver the %s point of %s %s: %v", carried.Point, carried.Obligation.Kind, carried.Obligation.Subject, err)
			}
			if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row.id); err != nil {
				t.Fatalf("finish the core_point row %d of %s: %v", row.id, key, err)
			}
			ran = true
			if delivered {
				applied = append(applied, fmt.Sprintf("%s %s %s", carried.Obligation.Kind, carried.Obligation.Subject, carried.Point))
			}
		}
		if !ran {
			return applied
		}
	}
}

// stepTells is each tell the obligation table made of a step obligation of task of key, as the
// outbox holds it, oldest first: the owner's notice after its work point (a notice row of kind
// core-obligation-owner: the table's OwnerNotice), the alert at its alert point (a
// controller_notice row of kind core-obligation-alert: IssueAlert) and the join of the outage item
// at its outage point (a core_outage row whose action is join: OutageJoin), each as "<row kind>
// <notice kind or action> <obligation subject>".
func stepTells(t *testing.T, pool *pgxpool.Pool, key, task string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind::text || ' ' || coalesce(payload->>'kind', payload->>'action') || ' ' || (payload->'obligation'->>'subject')
		from outbox where issue = $1 and payload->'obligation'->>'kind' = $2 and starts_with(payload->'obligation'->>'subject', $3)
		and (kind = 'notice' and payload->>'kind' = $4 or kind = 'controller_notice' and payload->>'kind' = $5
			or kind = 'core_outage' and payload->>'action' = 'join')
		order by id`, key, coreworkflow.ObligationStep, key+"/"+task+"/", string(record.CoreObligationOwnerNotice),
		string(record.CoreObligationAlertNotice))
	if err != nil {
		t.Fatalf("read the tells of the step obligations of %s's task %s: %v", key, task, err)
	}
	tells, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tells of the step obligations of %s's task %s: %v", key, task, err)
	}
	return tells
}

// pastEveryPoint is past the work point, the alert point and the outage point of an obligation
// opened under the default limits (coredaemon.DefaultLimits): the work limit of a delivery, 120 s,
// and the budget after it, 1900 s, put the alert point 2000 s and the outage point 2010 s after the
// open.
const pastEveryPoint = 4000 * time.Second

// No owner, alert or outage point fires for the entry of a worker lost while its issue was held
// before the start of that entry is delivered. seedSinks' held plan on a clock the test moves; b's
// implementer's claim fails while held, and the clock moves past every point of a delivery's
// obligation (pastEveryPoint) while the hold stands, the core-point lane running each point that is
// due as the daemon does (sinksDuePoints, which leaves a point of a held issue waiting). Then the
// version that ends the hold (as in TestTheVersionThatEndsTheHoldSendsTheEntryOfAWorkerLostWhileHeld)
// sends b's entry 1, and the lane runs the points due at the version's moment, before that start
// is delivered: no tell of a step obligation of b (stepTells: the owner's notice, the alert and the
// outage join) is written. Then the start is delivered (deliveredToCore), the clock moves past
// every point again and the lane runs: none is written then either. Before, the core owed b's entry
// again with its step obligation while the issue was held, so the work, alert and outage points of
// that obligation fell due during the hold and, once the version ended it, fired before the start
// was delivered: the architect was told, the deployment's people alerted and the outage item joined
// for a start nobody could have sent.
//
// Its control is TestTheWorkLimitOfAnUndeliveredEntryOfAnUnheldIssueStillFires.
func TestAWorkerLostWhileHeldTellsNoOwnerAlertOrOutageBeforeItsStartIsDelivered(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock = clock.Now
	apply := applyFacts(t, pool, engine)
	rebooted(t, pool)
	joinFactSpent(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1}))
	heldForSinks(t, pool, engine, root.Key, "after the boot", phase.Implementing)
	joinFactSpent(t, "b's implementer's failure", apply("b-implementer-failed", bWorkerLost(t, root)))
	clock.now = clock.now.Add(pastEveryPoint)
	t.Logf("points run %s after the failure, the issue held: %v", pastEveryPoint, sinksDuePoints(t, pool, engine, root.Key))
	if tells := stepTells(t, pool, root.Key, "b"); len(tells) != 0 {
		t.Fatalf("the tells of b's step while %s is held = %v, want none", root.Key, tells)
	}

	mustTake(t, "the version that ends the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer"}), keyed(t, "b", "", []string{"implementer"}),
		keyed(t, "c", "", []string{"implementer", "tester"}, "a", "b"))))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
		t.Fatalf("%s after the version stands %s, want the hold ended", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].Entry != 1 || starts[0].OwedEffect == 0 {
		t.Fatalf("the implementer's starts of %s after the version = %+v, want b's entry 1 sent again once, carrying the core's owe (%s)",
			root.Key, starts, sinksSeen(t, pool, engine, root.Key))
	}
	t.Logf("points run at the version, its start undelivered: %v", sinksDuePoints(t, pool, engine, root.Key))
	if tells := stepTells(t, pool, root.Key, "b"); len(tells) != 0 {
		t.Fatalf("the tells of b's step after the version, before its start is delivered = %v, want none: the entry the version sends is owed from the version on", tells)
	}

	deliveredToCore(t, pool, engine, root.Key)
	clock.now = clock.now.Add(pastEveryPoint)
	t.Logf("points run %s after the start's delivery: %v", pastEveryPoint, sinksDuePoints(t, pool, engine, root.Key))
	if tells := stepTells(t, pool, root.Key, "b"); len(tells) != 0 {
		t.Fatalf("the tells of b's step after its start was delivered = %v, want none", tells)
	}
}

// The control of TestAWorkerLostWhileHeldTellsNoOwnerAlertOrOutageBeforeItsStartIsDelivered: the
// same lost worker on an issue the hold does not hold (seedSinks' plan whose b needs a) has its
// entry owed again and sent at once, and while that start stays undelivered past every point of
// its obligation (pastEveryPoint), the work limit still fires: the lane's points write the owner's
// notice, the alert and the outage join of b's step obligation (stepTells), one each. So stepTells
// reads each tell where one is written.
func TestTheWorkLimitOfAnUndeliveredEntryOfAnUnheldIssueStillFires(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone, bNeeds: []string{"a"}})
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock = clock.Now
	apply := applyFacts(t, pool, engine)
	rebooted(t, pool)
	joinFactSpent(t, "the boot", apply("boot", intake.DaemonBooted{Boot: 1}))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held {
		t.Fatalf("the control's %s stands %s after the boot, want it not held", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	joinFactSpent(t, "b's implementer's failure", apply("b-implementer-failed", bWorkerLost(t, root)))
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].Entry != 1 || starts[0].OwedEffect == 0 {
		t.Fatalf("the implementer's starts of %s after its failure = %+v, want b's entry 1 sent again at once, carrying the core's owe", root.Key, starts)
	}
	clock.now = clock.now.Add(pastEveryPoint)
	t.Logf("points run %s after the failure, its start undelivered: %v", pastEveryPoint, sinksDuePoints(t, pool, engine, root.Key))
	subject := fmt.Sprintf("%s/b/1/%s/1", root.Key, claim.RoleImplementer)
	want := []string{
		"notice " + string(record.CoreObligationOwnerNotice) + " " + subject,
		"controller_notice " + string(record.CoreObligationAlertNotice) + " " + subject,
		"core_outage join " + subject,
	}
	if tells := stepTells(t, pool, root.Key, "b"); !slices.Equal(tells, want) {
		t.Fatalf("the tells of b's step past every point of its undelivered start = %v, want %v", tells, want)
	}
}
