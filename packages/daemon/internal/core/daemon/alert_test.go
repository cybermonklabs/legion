package daemon_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// stepFn is a step of the table: StepTable, or a planted fault of it.
type stepFn func(daemon.Limits, daemon.Table, daemon.TableEvent) (daemon.Table, []daemon.TableEffect)

// alertBreaks is how a run of step from start breaks R7's alert point, as the Lean copy's
// alert_once states it: a step tells the controller; an alert names a
// recipient, or answers anything but the alert point event of an open entry not yet alerted, at or
// after that point; or an entry open at its alert point event is alerted other than once in the run.
func alertBreaks(step stepFn, l daemon.Limits, start daemon.Table, evs []daemon.TableEvent) []string {
	var breaks []string
	alerts := map[daemon.ID]int{}
	due := map[daemon.ID]bool{}
	tab := start
	for i, e := range evs {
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
// If this test fails because it is brittle, delete it.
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
