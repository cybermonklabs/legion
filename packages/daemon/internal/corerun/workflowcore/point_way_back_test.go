package workflowcore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// obligationsVersion is the migration that makes the project's obligation table
// (20261217002204_core_obligations), whose way back drops it and keeps the runner's spent keys.
const obligationsVersion = 20261217002204

// wayBackAndPlanAgain rolls the obligation table's migration back alone, by the way back its
// header carries, and applies it again, so the project has no table while the runner keeps every
// key it spent. The issue then plans again, on the planner's entry 2, and the planner's report
// owes the implementer its task anew: the first obligation of the table made again.
func wayBackAndPlanAgain(t *testing.T, r *rig, report workflow.Report) {
	t.Helper()
	wayBack, err := migrations.WayBack(obligationsVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), wayBack); err != nil {
		t.Fatalf("run the way back of %d: %v", obligationsVersion, err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version != obligationsVersion {
			continue
		}
		if _, err := r.pool.Exec(t.Context(), m.SQL); err != nil {
			t.Fatalf("apply %d again: %v", obligationsVersion, err)
		}
		if _, err := r.pool.Exec(t.Context(), `insert into schema_version (version) values ($1::bigint)`, m.Version); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.count(`select count(*) from core_events where key like 'point:LEGION:%'`); n == 0 {
		t.Fatal("no point key is spent after the way back: the case is not reached")
	}

	recordtest.Seed(t, r.pool, record.Issue{Key: issueKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: issueKey, Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1},
		phase.Planning)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 2, Task: "plan the work again", Given: "plan the work again"})
	again := report
	again.Key, again.Claim, again.Entry, again.Commit, again.Record, again.Version =
		"handoff:LEGION-208:7:7:7:planner:planning:default:0:2:c3:", runOf(t, r.load(workflow.NewRestart(0)), string(claim.RolePlanner)).Claim,
		2, "c3", "rec-plan-2", 2
	if owes := workflowEffects(r.apply(again.Key, workflow.NewReport(0, again)).Effects); len(owes) == 0 || owes[0].Kind != workflow.EffectOweTask {
		t.Fatalf("the planner's second report emitted %+v, want the implementer's task owed", owes)
	}
}

// A point the table asks after its migration's way back and a second upgrade still fires: the
// planner's report owes the implementer its task, whose work point fires at the delivery bound.
// The way back and the second upgrade follow, and the issue plans again (wayBackAndPlanAgain): the
// implementer's task owed anew has a work point that fires at its bound.
//
// The fault it catches is a point that reuses the key of a point spent before the way back (its
// control: point ids the new table mints from 1 again, so the new work point is answered as a
// repeat and fires nothing).
func TestAWorkPointFiresAfterTheObligationTablesWayBackAndASecondUpgrade(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	deliverBound := time.Duration(limits.WorkDeliver) * time.Millisecond
	r.clock.Advance(deliverBound)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("the implementer's work point at the delivery bound: Sweep = %d, %v; want 1, nil", n, err)
	}

	wayBackAndPlanAgain(t, r, report)
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'work'`); n != 1 {
		t.Fatalf("work points queued after the planner's second report = %d, want its owed task's one", n)
	}
	r.clock.Advance(deliverBound)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("the work point of the task owed after the way back, at its delivery bound: Sweep = %d, %v; want 1, nil", n, err)
	}
}

// The first outage after the obligation table's way back and a second upgrade opens an item no
// outage opened before: Dispatch keeps each outage item by its project and number, and refuses a
// join to an item that has ended. The implementer's owed task reaches its outage point, which
// opens an item. After the way back and the second upgrade, the issue plans again
// (wayBackAndPlanAgain), and the task owed anew reaches its outage point: the one outage row it
// queues names an item above the one opened before.
//
// The fault it catches is an outage item reused across the way back (its control: a table whose
// items start at 0 again names item 1, which Dispatch holds as ended, so the outage is never told).
func TestTheFirstOutageAfterTheObligationTablesWayBackOpensANewItem(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	outageAt := time.Duration(limits.WorkDeliver+limits.Budget()-limits.Runner) * time.Millisecond
	r.clock.Advance(outageAt)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 3 {
		t.Fatalf("the work, controller and outage points before the way back: Sweep = %d, %v; want 3, nil", n, err)
	}
	before := r.count(`select coalesce(max((payload->>'item')::bigint), 0) from outbox where kind = 'core_outage' and project = 'LEGION'`)
	if before < 1 {
		t.Fatalf("the outage point before the way back opened item %d; want an item: the case is not reached", before)
	}

	wayBackAndPlanAgain(t, r, report)
	r.clock.Advance(outageAt)
	if n, err := r.daemon().Sweep(t.Context()); err != nil {
		t.Fatalf("the points after the way back: Sweep = %d, %v", n, err)
	}
	if rows := r.count(`select count(*) from outbox where kind = 'core_outage' and project = 'LEGION'`); rows != 1 {
		t.Fatalf("outage rows after the way back = %d, want the one join of the new outage", rows)
	}
	if after := r.count(`select coalesce(max((payload->>'item')::bigint), 0) from outbox where kind = 'core_outage' and project = 'LEGION'`); after <= before {
		t.Fatalf("the first outage after the way back names item %d; want an item above %d, the last item opened before the way back", after, before)
	}
}
