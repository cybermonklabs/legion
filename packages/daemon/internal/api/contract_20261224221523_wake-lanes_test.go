package api

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: wakeLanesContract,
		carry: withGoldenWakeLanes,
		states: func(*testing.T) []State {
			states := []State{}
			for _, verdict := range []string{intake.WakeLaneGatePass, intake.WakeLaneGateRefused, intake.WakeLaneGateUnknown} {
				view := goldenWakeLanes()
				view.Gate.Verdict = verdict
				states = append(states, State{WakeLanes: &view})
			}
			return states
		},
	})
}

func goldenWakeLanes() WakeLanesView {
	since := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	return WakeLanesViewOf(intake.WakeLaneReading{
		ProjectLane: "legion-go-LEGION-wake-project", ReadingBothSince: since, Window: intake.WakeLaneGateWindow,
		OwnLaneApplied: 12, SharedOnlyMisses: 1,
		Misses: []intake.WakeLaneMiss{{Session: "ses_implementer_208", EventID: "legion.wake.agent.ses_implementer_208.7f3c",
			AppliedAt: since.Add(3 * time.Hour)}},
		Gate: intake.WakeLaneGate{Verdict: intake.WakeLaneGateRefused,
			Reason: "1 shared-only misses in the window, the newest of sessions ses_implementer_208"},
	})
}

func withGoldenWakeLanes(state State) State {
	view := goldenWakeLanes()
	state.WakeLanes = &view
	return state
}

func TestTheStateCarriesTheDaemonsWakeLaneReadingFromItsCurrentEntry(t *testing.T) {
	t.Parallel()
	state := withGoldenWakeLanes(populatedState(t))
	at := entryNumber(wakeLanesContract)
	for _, contract := range []int{at - 1, at} {
		body, lines := stateNarrowedStating(t, state, "192.0.2.1:41000", nil, contract)
		served, carried := keysOf(t, body)["wakeLanes"]
		if below := contract < at; below == carried {
			t.Errorf("a caller at %d was served wakeLanes %s (carried %t), want it carried only from %d", contract, served, carried, at)
		}
		said := false
		for _, line := range lines {
			said = said || line.Dropped == "wakeLanes"
		}
		if said != (contract < at) {
			t.Errorf("a caller at %d was written a line dropping wakeLanes = %t, want %t", contract, said, contract < at)
		}
	}
}
