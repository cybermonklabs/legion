package workflowcore_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// openNext writes what a re-admission writes of the issue before its core event: generation 8, the
// plan of generation 7 carried with each task where it stood where carry says so (CarryPlan), and
// the open runs the carried plan holds running at their place moved to generation 8
// (CarryOpenRuns) where runs says so too, as this release's re-admission does and an earlier
// release's did not.
func (r *rig) openNext(carry, runs bool) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if carry {
			if err := records.CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
				return err
			}
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		next := *issue
		next.Generation, next.TreeGeneration = 8, 8
		if err := recordtest.WriteIssue(ctx, tx, records, next); err != nil {
			return err
		}
		if carry && runs {
			return records.CarryOpenRuns(ctx, tx, issueKey, 7, 8)
		}
		return nil
	})
}

// The deploy of this release finds owes an earlier release left when it opened a generation, which
// the loader now reads only for the opening of a generation: the boot opens each such issue's
// generation in the core (workflow.Engine.OpenLeftGenerations), carrying the open runs of the
// generations left that the plan carries at their place, then the owes the opening carries, and
// withdrawing every other. A second boot finds nothing left.
func TestTheBootOpensEachGenerationAnEarlierReleaseLeftOwing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		carry bool
	}{
		{name: "a carried plan carries the owe and its run", carry: true},
		{name: "a fresh generation withdraws the owe", carry: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			first := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
			if len(first) == 0 || first[0].Kind != workflow.EffectOweTask {
				t.Fatalf("the report's effects = %+v, want an owed task first: the case's premise", first)
			}
			owe := first[0]
			subject := "LEGION-208/default/2/implementer/1"
			r.openNext(tc.carry, false)
			if owed := r.load(workflow.NewReadmitted(0)).Owed; len(owed) != 1 || owed[0].Effect != owe.ID {
				t.Fatalf("before the boot the generation left owes %+v, want the owe %d: the case's premise", owed, owe.ID)
			}
			records := record.NewStore()
			eng := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler),
				workflowtest.Core)
			// The daemon's boot runs it in a transaction of its own (store.Transact), as here.
			boot := func() []string {
				var opened []string
				if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					opened, err = eng.OpenLeftGenerations(ctx, tx)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return opened
			}
			if opened := boot(); !slices.Equal(opened, []string{issueKey}) {
				t.Fatalf("the boot opened %v, want %s", opened, issueKey)
			}
			if owed := r.load(workflow.NewReadmitted(0)).Owed; owed != nil {
				t.Errorf("after the boot the generations left owe %+v, want nothing", owed)
			}
			if tc.carry {
				if got := r.liveGeneration(subject, int64(owe.ID)); got != 8 {
					t.Errorf("the carried owe's live obligation is of generation %d, want 8", got)
				}
				if owed := r.load(workflow.Event{}).Owed; len(owed) != 1 || owed[0].Effect != owe.ID {
					t.Errorf("after the boot the issue owes %+v, want the carried owe %d", owed, owe.ID)
				}
				if n := r.count(`select count(*) from step_starts where issue = $1 and generation = 8 and run = 'open' and role = 'implementer'`, issueKey); n != 1 {
					t.Errorf("open implementer runs of generation 8 = %d, want the carried run", n)
				}
			} else if n := r.liveGeneration(subject, int64(owe.ID)); n != 0 {
				t.Errorf("the withdrawn owe's live obligation is of generation %d, want none", n)
			}
			if opened := boot(); opened != nil {
				t.Errorf("a second boot opened %v, want nothing", opened)
			}
		})
	}
}

// liveGeneration is the generation the live projection of the step obligation of subject and
// episode names (core_live_obligations), 0 where it holds none.
func (r *rig) liveGeneration(subject string, episode int64) int64 {
	r.t.Helper()
	return int64(r.count(`select coalesce(max(generation), 0) from core_live_obligations where core = 'workflow' and kind = 'step'
		and subject = $1 and episode = $2`, subject, episode))
}

// points is each point the outbox holds of the obligation of subject and episode, as "<point>@<due>",
// in row order.
func (r *rig) points(subject string, episode int64) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select payload from outbox where issue = $1 and kind = $2 order by id`,
		issueKey, string(record.OutboxKindCorePoint))
	if err != nil {
		r.t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, body := range bodies {
		var p record.CorePoint
		if err := json.Unmarshal(body, &p); err != nil {
			r.t.Fatal(err)
		}
		if p.Obligation.Subject == subject && p.Obligation.Episode == episode {
			got = append(got, p.Point+"@"+strconv.FormatInt(p.Due, 10))
		}
	}
	return got
}

// The loader gives the core the owes of the issue's generation alone: an owe whose live obligation
// is of a generation the issue has left is no owe of the generation it stands in. The opening of
// the new generation (readmitted), the one event that carries or withdraws such an owe, reads those
// owes alone. The copy's OwesApart rests on this contract.
func TestTheLoaderOwesOnlyTheIssuesGenerationButToItsOpening(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
	if len(first) == 0 || first[0].Kind != workflow.EffectOweTask {
		t.Fatalf("the report's effects = %+v, want an owed task first: the case's premise", first)
	}
	owe := first[0]
	want := []workflow.Owed{{Effect: owe.ID, Claim: owe.Owe.Claim, Task: "default", Place: 2, Role: "implementer", Entry: 1}}
	if owed := r.load(workflow.Event{}).Owed; !reflect.DeepEqual(owed, want) {
		t.Fatalf("at generation 7 the issue owes %+v, want %+v: the control", owed, want)
	}
	r.openNext(false, false)
	if owed := r.load(workflow.Event{}).Owed; owed != nil {
		t.Fatalf("at generation 8 the issue owes %+v, want nothing: the owe is of generation 7", owed)
	}
	if owed := r.load(workflow.NewReadmitted(0)).Owed; !reflect.DeepEqual(owed, want) {
		t.Fatalf("the opening of generation 8 reads the owes %+v, want generation 7's %+v, which it carries or withdraws", owed, want)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update core_live_obligations set generation = 8 where core = 'workflow' and kind = 'step' and episode = $1`, int64(owe.ID))
		return err
	})
	if owed := r.load(workflow.Event{}).Owed; !reflect.DeepEqual(owed, want) {
		t.Fatalf("with its live obligation carried to generation 8 the issue owes %+v, want %+v", owed, want)
	}
	if owed := r.load(workflow.NewReadmitted(0)).Owed; owed != nil {
		t.Fatalf("with its live obligation carried to generation 8 the opening reads the owes %+v, want none of a generation left", owed)
	}
}

// The runner writes an open obligation's live projection in the apply that opens it (SaveAt), so an
// open step obligation with none is a broken store, and the load refuses it rather than read an owe
// of no generation.
func TestALoadRefusesAnOpenStepObligationWithNoLiveProjection(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
	if len(first) == 0 || first[0].Kind != workflow.EffectOweTask {
		t.Fatalf("the report's effects = %+v, want an owed task first: the case's premise", first)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from core_live_obligations where core = 'workflow' and kind = 'step' and episode = $1`, int64(first[0].ID))
		return err
	})
	var err error
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		kept, readErr := keptOf(ctx, tx)
		if readErr != nil {
			return readErr
		}
		_, err = r.adapter().Load(ctx, tx, issueKey, workflow.Event{}, kept)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "has no live projection") {
		t.Fatalf("the load of an open step obligation with no live projection answered %v, want its refusal", err)
	}
}

// The opening of a generation that carries the plan carries the owe of a task it carries at the
// owe's place: its episode stays open, so its deadline and its points stand as they were (a
// re-admission resets no limit), and its live obligation and its queued start move to the issue's
// generation, beside the run the record carried. A generation that carries no plan withdraws it,
// and ends the run it was owed for under its own generation.
func TestTheOpeningOfAGenerationCarriesAnOweWithItsStartAndItsPoints(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		carry bool
	}{
		{name: "a carried plan carries the owe", carry: true},
		{name: "a fresh generation withdraws the owe", carry: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, report := planned(t)
			first := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
			if len(first) == 0 || first[0].Kind != workflow.EffectOweTask {
				t.Fatalf("the report's effects = %+v, want an owed task first: the case's premise", first)
			}
			owe := first[0]
			subject := "LEGION-208/default/2/implementer/1"
			ref := composed.ID{Kind: workflow.ObligationStep, Subject: subject, Episode: int64(owe.ID)}
			pointsBefore := r.points(subject, int64(owe.ID))
			if len(pointsBefore) == 0 || r.liveGeneration(subject, int64(owe.ID)) != 7 {
				t.Fatalf("the owe's points %v at live generation %d, want its points at generation 7: the case's premise",
					pointsBefore, r.liveGeneration(subject, int64(owe.ID)))
			}
			r.openNext(tc.carry, true)
			effects := workflowEffects(r.apply("readmitted:LEGION-208:8", workflow.NewReadmitted(0)).Effects)
			starts := r.starts()
			if tc.carry {
				wantCarry := workflow.Owe{Claim: owe.Owe.Claim, Role: "implementer", Task: "default", Place: 2, Entry: 1}
				if len(effects) != 1 || effects[0].Kind != workflow.EffectCarryOwe || !reflect.DeepEqual(effects[0].Owe, wantCarry) {
					t.Fatalf("the opening emitted %+v, want the carry of %+v alone", effects, wantCarry)
				}
				r.requireTableEntry(ref, true)
				if got := r.liveGeneration(subject, int64(owe.ID)); got != 8 {
					t.Errorf("the carried owe's live obligation is of generation %d, want 8", got)
				}
				if len(starts) != 1 || starts[0].Generation != 8 || starts[0].ObligationGeneration != 8 || starts[0].OwedEffect != int64(owe.ID) {
					t.Errorf("the outbox holds the starts %+v, want the owe's one start carried to generation 8", starts)
				}
				if got := r.points(subject, int64(owe.ID)); !slices.Equal(got, pointsBefore) {
					t.Errorf("the carried owe's points are %v, want %v as they stood", got, pointsBefore)
				}
				if n := r.count(`select count(*) from step_starts where issue = $1 and generation = 8 and run = 'open' and role = 'implementer'`, issueKey); n != 1 {
					t.Errorf("open implementer runs of generation 8 = %d, want the carried run", n)
				}
				if owed := r.load(workflow.Event{}).Owed; len(owed) != 1 || owed[0].Effect != owe.ID {
					t.Errorf("after the opening the issue owes %+v, want the carried owe %d", owed, owe.ID)
				}
				return
			}
			// A withdrawal is the obligation table's (composed.MootEvent), so the opening's own
			// effects hold none: the table no longer holds the owe.
			if len(effects) != 0 {
				t.Fatalf("the opening emitted %+v, want the owe withdrawn alone, in the obligation table", effects)
			}
			r.requireTableEntry(ref, false)
			settled := workflowEffects(r.apply("settle:LEGION-208", workflow.NewSettle(0)).Effects)
			if len(settled) != 1 || settled[0].Kind != workflow.EffectEndStep || settled[0].Step.Generation != 7 {
				t.Fatalf("the settle after the opening emitted %+v, want the run of generation 7 ended", settled)
			}
			if n := r.count(`select count(*) from step_starts where issue = $1 and run = 'open'`, issueKey); n != 0 {
				t.Errorf("open runs = %d, want none", n)
			}
			if owed := r.load(workflow.NewReadmitted(0)).Owed; owed != nil {
				t.Errorf("after the opening the issue owes %+v, want nothing", owed)
			}
		})
	}
}

// A handed start that the core already owes is distinguished from one at a
// place the task has left, so the engine does not log a refused start for it.
func TestHandedStartAnswersAlreadyOwedOnlyAtTheOwedPlace(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	core := r.adapter()
	events := workflowcore.NewEvents(workflowcore.Runner(r.facts, core).WithClock(r.clock), core)
	for _, tc := range []struct {
		name     string
		position int
		want     record.StartAnswer
	}{
		{name: "the owed step", position: 2, want: record.StartOwedAlready},
		{name: "the step the task left", position: 1, want: record.StartNothing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got record.StartAnswer
			err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = events.Start(ctx, tx, issueKey, "already-owed:"+tc.name, "default",
					record.TaskPlace{Kind: record.PlaceStep, Position: tc.position}, false, "", record.WaitedStart{})
				return err
			})
			if err != nil || got != tc.want {
				t.Fatalf("handed start at step %d = %v, %v; want %v", tc.position, got, err, tc.want)
			}
		})
	}
}
