package daemon_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// stepFn is a step of the table: StepTable, or a planted fault of it.
type stepFn func(daemon.Limits, daemon.Table, daemon.TableEvent) (daemon.Table, []daemon.TableEffect)

// alertBreaks checks that a step never tells the controller, and that each ordinary obligation
// still open at its alert point is alerted exactly once, to no recipient. A technical read has no
// alert point, so even a point event that names it must not emit an alert.
func alertBreaks(step stepFn, l daemon.Limits, start daemon.Table, evs []daemon.TableEvent) ([]string, int) {
	var breaks []string
	alerts := map[daemon.ID]int{}
	due := map[daemon.ID]bool{}
	tab := start
	for i, e := range evs {
		entry, held := find(tab, e.Ref)
		atAlert := e.Kind == daemon.TablePoint && e.Point == daemon.PointAlert && held &&
			e.Ref.Kind != workflow.ObligationTechnicalRead && e.At >= entry.AlertPoint
		if atAlert {
			due[e.Ref] = true
		}
		next, effects := step(l, tab, e)
		for _, f := range effects {
			switch {
			case f.Kind == "controller_notice":
				breaks = append(breaks, fmt.Sprintf("event %d tells the controller of %v", i, f.Ref))
			case f.Kind == daemon.IssueAlert:
				alerts[f.Ref]++
				if f.To != "" {
					breaks = append(breaks, fmt.Sprintf("event %d alerts %v to %q", i, f.Ref, f.To))
				}
				if !atAlert || f.Ref != e.Ref || entry.Alerted {
					breaks = append(breaks, fmt.Sprintf("event %d alerts %v away from its alert point", i, f.Ref))
				}
			}
		}
		tab = next
	}
	for id, n := range alerts {
		if n > 1 {
			breaks = append(breaks, fmt.Sprintf("%v alerted %d times", id, n))
		}
	}
	for id := range due {
		if alerts[id] != 1 {
			breaks = append(breaks, fmt.Sprintf("%v open at its alert point, alerted %d times", id, alerts[id]))
		}
	}
	slices.Sort(breaks)
	return breaks, len(due)
}

func TestNoStepTellsTheControllerAndEachOpenObligationIsAlertedOnce(t *testing.T) {
	t.Parallel()
	for _, start := range starts {
		var due int
		for _, seed := range comparisonSeeds {
			l, evs := sequence(seed, start)
			breaks, checked := alertBreaks(daemon.StepTable, l, start, evs)
			due += checked
			if len(breaks) > 0 {
				t.Errorf("seed %d from %+v: %q", seed, start, breaks)
			}
		}
		if due == 0 {
			t.Errorf("no fixed sequence from %+v reached an ordinary obligation's alert point", start)
		}
	}
}

func TestATechnicalReadKeepsItsWorkAndRetryWithoutEscalation(t *testing.T) {
	t.Parallel()
	const opened core.Time = 200
	const due = opened + 30*60_000
	const retry = due + 60_000
	ref := daemon.ID{Kind: workflow.ObligationTechnicalRead, Subject: "LEG-7/a/1/technical-read", Episode: 1}
	limits := daemon.DefaultLimits()
	wantEntry := daemon.Entry{ID: ref, Owner: "LEG-7/architect", Created: opened, WorkPoint: due}
	tab, effects := daemon.StepTable(limits, daemon.Table{}, daemon.OpenEvent(opened, core.Open{
		Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode, Owner: "LEG-7/architect", WorkLimit: core.TechnicalReadBound,
	}))
	wantAsk := daemon.TableEffect{ID: 1, Kind: daemon.AskPoint, Ref: ref, Point: daemon.PointWork, At: due}
	if !slices.Equal(tab.Entries, []daemon.Entry{wantEntry}) || !slices.Equal(effects, []daemon.TableEffect{wantAsk}) {
		t.Fatalf("opening left %+v and emitted %+v, want only %+v and %+v", tab.Entries, effects, wantEntry, wantAsk)
	}

	work := daemon.PointEvent(due, ref, daemon.PointWork)
	atWork, effects := daemon.StepTable(limits, tab, work)
	wantEntry.WorkDue = true
	wantWork := daemon.TableEffect{ID: 2, Kind: daemon.AtWorkPoint, Ref: ref}
	if !slices.Equal(atWork.Entries, []daemon.Entry{wantEntry}) || !slices.Equal(effects, []daemon.TableEffect{wantWork}) {
		t.Fatalf("work point left %+v and emitted %+v, want only %+v and %+v", atWork.Entries, effects, wantEntry, wantWork)
	}
	for _, event := range []daemon.TableEvent{
		daemon.OwnerCheckEvent(due, ref),
		daemon.PointEvent(retry, ref, daemon.PointAlert),
		daemon.PointEvent(retry, ref, daemon.PointOutage),
	} {
		if next, effects := daemon.StepTable(limits, atWork, event); len(effects) != 0 || !reflect.DeepEqual(next, atWork) {
			t.Errorf("%s %s changed the table to %+v and emitted %+v; want no change or effects", event.Kind, event.Point, next, effects)
		}
	}

	pr := workflow.PullRequest{State: workflow.PullRequestOpen, Repo: "acme/widgets", Number: 42, Head: "h2"}
	held := workflow.State{
		Issue: "LEG-7", Owner: "LEG-7/architect", LastEffect: 1,
		Tasks: []workflow.Task{{ID: "a", At: 1, State: workflow.TaskHeld, Line: []workflow.LineStep{
			{Phase: workflow.Reviewing, Role: workflow.Reviewer},
		}}},
		Rows: []workflow.Row{{Task: "a", Place: 1, Role: workflow.Reviewer, Record: "review", Version: 1, Commit: "h2", Completed: opened,
			Decision: workflow.ReviewDecision{Deferred: workflow.DeferredStuck{
				Repo: "acme/widgets", Number: 42, Head: "h2", Record: "review", Version: 1, Episode: 1,
			}}}},
		PullRequest: pr, TechnicalReadPull: pr, TechnicalReads: []workflow.WorkPoint{workflow.WorkPoint(ref)},
	}
	rearmed, emitted := daemon.StepWorkflow(limits, daemon.WorkflowState{Table: tab, Issues: []workflow.State{held}}, daemon.WorkflowTableEvent(work))
	wantEntry.WorkDue, wantEntry.RetryPoint = false, retry
	wantRetry := daemon.WorkflowEffect{Part: daemon.PartTable, Table: daemon.TableEffect{
		ID: 3, Kind: daemon.AskPoint, Ref: ref, Point: daemon.PointWork, At: retry,
	}}
	if !slices.Equal(rearmed.Table.Entries, []daemon.Entry{wantEntry}) || !reflect.DeepEqual(emitted, []daemon.WorkflowEffect{wantRetry}) {
		t.Fatalf("held work point left %+v and emitted %+v, want only %+v and %+v", rearmed.Table.Entries, emitted, wantEntry, wantRetry)
	}
	if !reflect.DeepEqual(rearmed.Issues, []workflow.State{held}) {
		t.Fatalf("the work point changed the held review: %+v", rearmed.Issues)
	}
}

// The controls cover a controller notice at the alert point, missing and duplicate alerts, and
// an alert before the alert point.
var alertFaults = map[string]stepFn{
	"today's controller notice at the controller point": func(l daemon.Limits, t daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		next, effects := daemon.StepTable(l, t, e)
		effects = slices.Clone(effects)
		for i := range effects {
			if effects[i].Kind == daemon.IssueAlert {
				effects[i].Kind = "controller_notice"
			}
		}
		return next, effects
	},
	"a missing alert for an ordinary obligation": func(l daemon.Limits, t daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		next, effects := daemon.StepTable(l, t, e)
		if len(effects) == 1 && effects[0].Kind == daemon.IssueAlert {
			return next, nil
		}
		return next, effects
	},
	"a second alert for one obligation": func(l daemon.Limits, t daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		if entry, held := find(t, e.Ref); held && entry.Alerted && e.Kind == daemon.TablePoint &&
			e.Point == daemon.PointAlert && e.At >= entry.AlertPoint {
			t.LastEffect++
			return t, []daemon.TableEffect{{ID: t.LastEffect, Kind: daemon.IssueAlert, Ref: e.Ref}}
		}
		return daemon.StepTable(l, t, e)
	},
	"an alert before the alert point": func(l daemon.Limits, t daemon.Table, e daemon.TableEvent) (daemon.Table, []daemon.TableEffect) {
		if entry, held := find(t, e.Ref); held && !entry.Alerted && e.Kind == daemon.TablePoint &&
			e.Point == daemon.PointAlert && e.At < entry.AlertPoint {
			e.At = entry.AlertPoint
		}
		return daemon.StepTable(l, t, e)
	},
}

// The control of the check above: each planted fault breaks the alert point on some fixed sequence,
// and alertBreaks reports it there.
func TestAlertBreaksCatchesEachPlantedFault(t *testing.T) {
	t.Parallel()
	for name, fault := range alertFaults {
		caught := false
		for _, start := range starts {
			for _, seed := range comparisonSeeds {
				l, evs := sequence(seed, start)
				if breaks, _ := alertBreaks(fault, l, start, evs); len(breaks) > 0 {
					caught = true
				}
			}
		}
		if !caught {
			t.Errorf("no fixed sequence catches the planted fault %q", name)
		}
	}
}
