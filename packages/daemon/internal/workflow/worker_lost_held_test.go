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

func bWorkerLost(t *testing.T, root record.Issue) intake.ClaimFailed {
	t.Helper()
	return intake.ClaimFailed{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "implementer-2"),
		Reason: budgetRanOut, StartRow: 41}
}

func lostPoints(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) int {
	t.Helper()
	var points int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `select count(*) from processed_events where source = 'worker-lost' and starts_with(event_id, $1)`,
			fmt.Sprintf("%s:%d:", key, generation)).Scan(&points)
	})
	return points
}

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

func stepTells(t *testing.T, pool *pgxpool.Pool, key, task string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `with tells as (
		select id, kind, payload,
			case when kind = 'dispatch_message'
				then split_part(split_part(payload->>'body', 'Obligation ' || $2 || ' ', 2), ' episode ', 1)
				else payload->'obligation'->>'subject' end as subject
		from outbox where issue = $1)
		select kind::text || ' ' || coalesce(payload->>'kind', payload->>'action', 'obligation') || ' ' || subject
		from tells where starts_with(subject, $3)
		and (kind = 'dispatch_message' or payload->'obligation'->>'kind' = $2
			and (kind = 'notice' and payload->>'kind' = $4 or kind = 'controller_notice' and payload->>'kind' in ($5, $6)
				or kind = 'core_outage' and payload->>'action' = 'join'))
		order by id`, key, coreworkflow.ObligationStep, key+"/"+task+"/", string(record.CoreObligationOwnerNotice),
		string(record.CoreObligationAlertNotice), string(record.CoreObligationControllerNotice))
	if err != nil {
		t.Fatalf("read the tells of the step obligations of %s's task %s: %v", key, task, err)
	}
	tells, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tells of the step obligations of %s's task %s: %v", key, task, err)
	}
	return tells
}

const pastEveryPoint = 4000 * time.Second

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
		keyed(t, "c", "", []string{"tester"}, "a", "b"))))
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
		"dispatch_message obligation " + subject,
		"core_outage join " + subject,
	}
	if tells := stepTells(t, pool, root.Key, "b"); !slices.Equal(tells, want) {
		t.Fatalf("the tells of b's step past every point of its undelivered start = %v, want %v", tells, want)
	}
}
