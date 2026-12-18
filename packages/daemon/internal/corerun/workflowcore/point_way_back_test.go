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
// (20261217084904_core_obligations), whose way back drops it and keeps the runner's spent keys.
const obligationsVersion = 20261217084904

// A point the table asks after its migration's way back and a second upgrade still fires: the
// planner's report owes the implementer its task, whose work point fires at the delivery bound.
// The obligation table's migration is then rolled back alone, by the way back its header carries,
// and applied again, so the table starts empty while the runner keeps every key it spent. The
// issue then plans again, and the implementer's task owed anew has a work point that fires at its
// bound.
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

	// The issue plans again, on the planner's entry 2, and the planner's report owes the implementer
	// its task anew: the table's first obligation since the way back, with its work point.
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
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'work'`); n != 1 {
		t.Fatalf("work points queued after the planner's second report = %d, want its owed task's one", n)
	}
	r.clock.Advance(deliverBound)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("the work point of the task owed after the way back, at its delivery bound: Sweep = %d, %v; want 1, nil", n, err)
	}
}
