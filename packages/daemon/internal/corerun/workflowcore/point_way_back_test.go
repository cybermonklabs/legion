package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// obligationsVersion is the migration that makes the project's obligation table
// (20261217084904_core_obligations), whose way back drops it and keeps the runner's spent keys.
const obligationsVersion = 20261217084904

// issueTablesVersion is the migration that splits the project's obligation table into the tables of
// its issues (20261222113925_core_issue_tables), whose way back joins them into the project table
// again. It stands above obligationsVersion, so a rollback runs its way back first.
const issueTablesVersion = 20261222113925

const issueTablesFenceVersion = 20261222114141

// errPointNotFired is what the check of TestAWorkPointFiresAfterTheObligationTablesWayBackAndASecondUpgrade
// answers where the work point of the obligation owed after the way back does not fire.
var errPointNotFired = errors.New("the work point of the obligation owed after the way back did not fire")

// rollBackAndUpgrade runs the way back of each of versions on the rig's store, in the order given,
// newest first, as a rollback runs them, and then applies each again, oldest first, with its
// version row, as a second upgrade applies it.
func (r *rig) rollBackAndUpgrade(versions ...int) {
	r.t.Helper()
	for _, version := range versions {
		wayBack, err := migrations.WayBack(version)
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.pool.Exec(r.t.Context(), wayBack); err != nil {
			r.t.Fatalf("run the way back of %d: %v", version, err)
		}
	}
	all, err := migrations.All()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, m := range all {
		if !slices.Contains(versions, m.Version) {
			continue
		}
		if _, err := r.pool.Exec(r.t.Context(), m.SQL); err != nil {
			r.t.Fatalf("apply %d again: %v", m.Version, err)
		}
		if _, err := r.pool.Exec(r.t.Context(), `insert into schema_version (version) values ($1::bigint)`, m.Version); err != nil {
			r.t.Fatal(err)
		}
	}
}

// A point the table asks after its migrations' way back and a second upgrade still fires: the
// planner's report owes the implementer its task, whose work point fires at the delivery bound. The
// obligation tables' migrations are then rolled back, the split per issue first and then the
// project table, by the ways back their headers carry, and applied again, so the tables start
// empty, their counters at 0, while the runner keeps every key it spent. The issue then plans
// again, and the implementer's task owed anew asks its points under the ids the first one did, and
// its work point fires at its bound.
//
// The fault it catches is a point whose key a point spent before the way back: the key of a point
// names its obligation and the point (point:<project>:<kind>:<episode>:<point>:<subject>), and the
// new obligation's episode is the new owe effect's id, which the runner minted above every id it
// minted before, whereas a key of the effect's id would be spent already. The control spends the
// new work point's key before its bound, and the check must find that the point fires nothing.
func TestAWorkPointFiresAfterTheObligationTablesWayBackAndASecondUpgrade(t *testing.T) {
	t.Parallel()
	t.Run("the runner", func(t *testing.T) {
		t.Parallel()
		r, report := planned(t)
		if err := workPointAfterTheWayBack(r, report, false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: the new work point's key is spent before its bound", func(t *testing.T) {
		t.Parallel()
		r, report := planned(t)
		err := workPointAfterTheWayBack(r, report, true)
		if !errors.Is(err, errPointNotFired) {
			t.Fatalf("the check of a spent key answered %v; want the error %q", err, errPointNotFired)
		}
		t.Logf("the check caught the spent key: %v", err)
	})
}

// workPointAfterTheWayBack is the check of
// TestAWorkPointFiresAfterTheObligationTablesWayBackAndASecondUpgrade; spend spends the work point's
// key of the obligation owed after the way back before its bound.
func workPointAfterTheWayBack(r *rig, report workflow.Report, spend bool) error {
	r.t.Helper()
	first := r.apply(report.Key, workflow.NewReport(0, report))
	deliverBound := time.Duration(limits.WorkDeliver) * time.Millisecond
	r.clock.Advance(deliverBound)
	if n, err := r.daemon().Sweep(r.t.Context()); err != nil || n != 1 {
		r.t.Fatalf("the implementer's work point at the delivery bound: Sweep = %d, %v; want 1, nil", n, err)
	}

	r.rollBackAndUpgrade(issueTablesFenceVersion, issueTablesVersion, obligationsVersion)
	if n := r.count(`select count(*) from core_events where key like 'point:LEGION:%'`); n == 0 {
		r.t.Fatal("no point key is spent after the way back: the case is not reached")
	}

	// The issue plans again, on the planner's entry 2, and the planner's report owes the implementer
	// its task anew: the table's first obligation since the way back, with its work point.
	recordtest.Seed(r.t, r.pool, record.Issue{Key: issueKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: issueKey, Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1},
		phase.Planning)
	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 2, Task: "plan the work again", Given: "plan the work again"})
	again := report
	again.Key, again.Claim, again.Entry, again.Commit, again.Record, again.Version =
		"handoff:LEGION-208:7:7:7:planner:planning:default:0:2:c3:", runOf(r.t, r.load(workflow.Event{}), string(claim.RolePlanner)).Claim,
		2, "c3", "rec-plan-2", 2
	second := r.apply(again.Key, workflow.NewReport(0, again))
	owes := workflowEffects(second.Effects)
	if len(owes) == 0 || owes[0].Kind != workflow.EffectOweTask {
		r.t.Fatalf("the planner's second report emitted %+v, want the implementer's task owed", owes)
	}
	if asked, before := askedPoints(second.Effects), askedPoints(first.Effects); len(asked) != 3 || !slices.Equal(asked, before) {
		r.t.Fatalf("the open after the way back asked its points as the effects %v, the first open as %v; want the same three ids: the case's premise",
			asked, before)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'work'`); n != 1 {
		r.t.Fatalf("work points queued after the planner's second report = %d, want its owed task's one", n)
	}
	if spend {
		o := owes[0].Owe
		id := composed.ID{Kind: workflow.ObligationStep, Subject: fmt.Sprintf("%s/%s/%d/%s/%d", issueKey, o.Task, o.Place, o.Role, o.Entry),
			Episode: int64(owes[0].ID)}
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into core_events (core, subject, key, at, source_at, effects) values ($1, $2, $3, 0, 0, '[]')`,
				workflowcore.Name, issueKey, pointKey(rigProject, id, composed.PointWork))
			return err
		})
	}
	r.clock.Advance(deliverBound)
	if n, err := r.daemon().Sweep(r.t.Context()); err != nil || n != 1 {
		return fmt.Errorf("%w: at its delivery bound, Sweep = %d, %v; want 1, nil", errPointNotFired, n, err)
	}
	return nil
}

// askedPoints is the id of each point effects ask (ask_point), in order.
func askedPoints(effects []composed.WorkflowEffect) []core.EffectID {
	var asked []core.EffectID
	for _, f := range effects {
		if f.Part == composed.PartTable && f.Table.Kind == composed.AskPoint {
			asked = append(asked, f.Table.ID)
		}
	}
	return asked
}

// An obligation open across the way back of the split per issue and a second upgrade keeps its
// table and its points: the way back joins the issue's table into the project table the release
// before reads, holding the obligation, and the upgrade again splits it out as it was, so the
// issue's table reads back equal, and the obligation's work point fires at its bound once. The way
// back joins the issue's counter and the outage row's into the project table's one counter, the
// greatest of them, so the outage row's counter comes back at that greatest: its ids still rise.
func TestAnOpenObligationKeepsItsPointsAcrossTheSplitsWayBackAndASecondUpgrade(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	id, _ := opened(r, report)
	want := r.table()
	want.Outage.LastEffect = max(want.LastEffect, want.Outage.LastEffect)
	r.rollBackAndUpgrade(issueTablesFenceVersion, issueTablesVersion)
	if after := r.table(); !reflect.DeepEqual(after, want) {
		t.Fatalf("the issue's table after the way back and a second upgrade is %+v; want %+v", after, want)
	}
	work := r.holding(id).point(t, composed.PointWork)
	at := work.Due + limits.Runner
	r.clock.Set(wall(at))
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("the work point r after it, after the way back and a second upgrade: Sweep = %d, %v; want 1, nil", n, err)
	}
	if err := r.pointApplied(work, at, composed.OwnerNotice); err != nil {
		t.Fatal(err)
	}
}
