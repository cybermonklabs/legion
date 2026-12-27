package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func equalInputCounts(a, b []int64) bool {
	counts := make(map[int64]int)
	for _, q := range a {
		counts[q]++
	}
	for _, q := range b {
		counts[q]--
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestStopInputAccountingKeepsMultiplicity(t *testing.T) {
	for _, tc := range []struct {
		name       string
		completing bool
		event      agentsession.Event
	}{
		{"retry", false, agentsession.RetryStops{}},
		{"recovered", true, agentsession.Recovered{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := agentsession.State{Stops: []agentsession.Stop{{Seq: 7, Asked: true,
				Completing: tc.completing, Settled: []int64{1, 1, 7, 9}}}, Waiting: []int64{2, 9}}
			before := heldInputs(s)
			next, effects := agentsession.Step(s, tc.event)
			after := heldInputs(next)
			if !equalInputCounts(before, after) {
				t.Fatalf("input occurrences changed: before %v, after %v", before, after)
			}
			if len(effects) != 1 {
				t.Fatalf("got effects %v, want one completion", effects)
			}
			complete, ok := effects[0].(agentsession.CompleteStop)
			if !ok || complete.Request != 7 || slices.ContainsFunc(complete.Settled, func(q int64) bool { return q >= 7 }) {
				t.Fatalf("invalid completion: %v", effects[0])
			}
			if len(after) == 0 {
				t.Fatal("UNKNOWN: the control saw no input occurrences")
			}
			dropped := slices.Clone(after[1:])
			duplicated := append(slices.Clone(after), after[0])
			if equalInputCounts(before, dropped) || equalInputCounts(before, duplicated) {
				t.Fatalf("accounting accepted a loss or a duplicate: before %v, dropped %v, duplicated %v", before, dropped, duplicated)
			}
		})
	}
}
