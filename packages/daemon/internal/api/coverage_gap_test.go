package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func withCoverageGap(state State) State {
	state.Consumers = []ConsumerLagView{{Name: "dispatch", CoverageGap: &ConsumerCoverageGap{From: 4, To: 8, Reason: "retention"}}}
	return state
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  intakeCoverageGapContract,
		states: func(t *testing.T) []State { return []State{withCoverageGap(populatedState(t))} },
		carry:  withCoverageGap,
	})
}

func TestCoverageGapIsShownAndRemovedForOlderClients(t *testing.T) {
	t.Parallel()
	gap := &record.IntakeGap{From: 4, To: 8, Reason: record.IntakeGapRetention}
	state := State{Consumers: ConsumerLagViewsOf([]intake.ConsumerLag{{Name: "dispatch", Gap: gap}, {Name: "github"}})}
	if got := state.Consumers[0].CoverageGap; got == nil || got.From != 4 || got.To != 8 || got.Reason != "retention" {
		t.Fatalf("coverage gap = %+v, want retention 4–8", got)
	}
	older, changed := withoutIntakeCoverageGaps(state)
	if !changed || older.Consumers[0].CoverageGap != nil || state.Consumers[0].CoverageGap == nil {
		t.Fatalf("older shape = %+v, changed=%t; want the gap removed without mutating the original", older.Consumers, changed)
	}
	if _, changed := withoutIntakeCoverageGaps(older); changed {
		t.Fatal("stripping an already-absent gap reported a change")
	}
}

func TestCoverageGapRespectsTheCallerContract(t *testing.T) {
	t.Parallel()
	state := withCoverageGap(populatedState(t))
	handler := stateServer(t, state, podClaims(DaemonAPIVersion()))
	for _, tc := range []struct {
		name     string
		contract int
		want     bool
	}{
		{"older", entryNumber(intakeCoverageGapContract) - 1, false},
		{"current", entryNumber(intakeCoverageGapContract), true},
	} {
		// These share a handler; the mutation check below runs after both responses.
		t.Run(tc.name, func(t *testing.T) {
			var served struct {
				Consumers []map[string]json.RawMessage `json:"consumers"`
			}
			if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:4100", tc.contract), &served); err != nil {
				t.Fatal(err)
			}
			if len(served.Consumers) != 1 {
				t.Fatalf("consumers = %+v, want one", served.Consumers)
			}
			_, got := served.Consumers[0]["coverageGap"]
			if got != tc.want {
				t.Fatalf("coverageGap present = %t, want %t", got, tc.want)
			}
		})
	}
	if state.Consumers[0].CoverageGap == nil {
		t.Fatal("serving an older client mutated the original state")
	}
}
