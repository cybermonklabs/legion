package workflowcore_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// openNext writes what a re-admission writes of the issue before its core event: generation 8, the
// plan of generation 7 carried with each task where it stood where carry says so (CarryPlan), and
// the open runs the carried plan holds running at their place moved to generation 8
// (CarryOpenRuns).
func (r *rig) openNext(carry bool) {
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
		if carry {
			return records.CarryOpenRuns(ctx, tx, issueKey, 7, 8)
		}
		return nil
	})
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
// the new generation (readmitted), the one event that carries or withdraws such an owe, reads it.
// The copy's OwesApart rests on this contract.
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
	r.openNext(false)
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
			r.openNext(tc.carry)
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
			if len(effects) != 2 || effects[0].Kind != workflow.EffectMoot || effects[0].Moot.Subject != subject ||
				effects[1].Kind != workflow.EffectEndStep || effects[1].Step.Generation != 7 {
				t.Fatalf("the opening emitted %+v, want the owe withdrawn and its run of generation 7 ended", effects)
			}
			r.requireTableEntry(ref, false)
			if n := r.count(`select count(*) from step_starts where issue = $1 and run = 'open'`, issueKey); n != 0 {
				t.Errorf("open runs = %d, want none", n)
			}
			if owed := r.load(workflow.NewReadmitted(0)).Owed; owed != nil {
				t.Errorf("after the opening the issue owes %+v, want nothing", owed)
			}
		})
	}
}
