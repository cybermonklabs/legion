package daemon_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// stepFn is a step of the table: StepTable, or a planted fault of it.
type stepFn func(daemon.Limits, daemon.Table, daemon.TableEvent) (daemon.Table, []daemon.TableEffect)

// alertBreaks is how a run of step from start breaks R7's alert point (INFRA-6532 R7, version of
// 2026-12-19), as the Lean copy's alert_once states it: a step tells the controller; an alert names a
// recipient, or answers anything but the alert point event of an open entry not yet alerted, at or
// after that point; or an entry open at its alert point event is alerted other than once in the run.
// Each event of the issue run ins steps the table beside its outage row.
func alertBreaks(step stepFn, l daemon.Limits, start daemon.Table, ins []tableInput) []string {
	var breaks []string
	alerts := map[daemon.ID]int{}
	due := map[daemon.ID]bool{}
	tab := start
	for i, in := range ins {
		tab.Outage = in.Row
		e := in.Event
		entry, held := find(tab, e.Ref)
		atAlert := e.Kind == daemon.TablePoint && e.Point == daemon.PointAlert && held && e.At >= entry.AlertPoint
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
	return breaks
}

// No fixed sequence's step tells the controller, and each entry open at its alert point is alerted
// exactly once, to no recipient, at or after that point.
func TestNoStepTellsTheControllerAndEachOpenObligationIsAlertedOnce(t *testing.T) {
	t.Parallel()
	for _, start := range starts {
		for _, seed := range comparisonSeeds {
			l, evs := sequence(seed, start)
			if breaks := alertBreaks(daemon.StepTable, l, start, evs); len(breaks) > 0 {
				t.Errorf("seed %d from %+v: %q", seed, start, breaks)
			}
		}
	}
}

// alertFaults are the planted faults of the alert point: 0d2156a2's controller notice at its
// controller point (the same time as the alert point), a second alert for one obligation, and an
// alert before the alert point.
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
				if len(alertBreaks(fault, l, start, evs)) > 0 {
					caught = true
				}
			}
		}
		if !caught {
			t.Errorf("no fixed sequence catches the planted fault %q", name)
		}
	}
}
