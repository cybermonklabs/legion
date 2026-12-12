package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// withCoverageGap is state with one consumer's open coverage gap, another's gap given up, and a
// count of repair give-ups (the three keys of intakeCoverageGapContract).
func withCoverageGap(state State) State {
	state.Consumers = []ConsumerLagView{
		{Name: "dispatch", CoverageGap: &ConsumerCoverageGap{From: 4, To: 8, Reason: "retention", Held: "log down",
			LastError: "read Dispatch's global log after event 4: Dispatch answered 503; no read of the log past that event answers, so the log is taken as down"}},
		{Name: "github", GivenUpGap: &ConsumerGivenUpGap{From: 2, To: 3, Reason: "retention",
			ResolvedAt: time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC), Note: "gave up after 21 attempts; the 2 stream messages of the gap were not read again"}},
	}
	state.IntakeGiveUps.Repairs = []IntakeRepairGiveUpCountView{{Name: "dispatch", Open: 1}}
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
	open := &record.IntakeGap{From: 4, To: 8, Reason: record.IntakeGapRetention, Held: record.IntakeGapHeldLogDown, RepairError: "the log answers nothing"}
	resolved := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	givenUp := &record.IntakeGap{From: 2, To: 3, Reason: record.IntakeGapStreamRestored, ResolvedAt: resolved, Note: "1 given up", GivenUp: true}
	state := State{Consumers: ConsumerLagViewsOf([]intake.ConsumerLag{{Name: "dispatch", Gap: open}, {Name: "github", GivenUpGap: givenUp}, {Name: "wake"}})}
	if got := state.Consumers[0].CoverageGap; got == nil || got.From != 4 || got.To != 8 || got.Reason != "retention" || got.Held != "log down" ||
		got.LastError != "the log answers nothing" || state.Consumers[0].GivenUpGap != nil {
		t.Fatalf("dispatch's gaps = %+v and %+v, want retention 4–8 open, held as the log down with its repair's last error, and none given up", got, state.Consumers[0].GivenUpGap)
	}
	if got := state.Consumers[1].GivenUpGap; got == nil || got.From != 2 || got.To != 3 || got.Reason != "stream restored" ||
		!got.ResolvedAt.Equal(resolved) || got.Note != "1 given up" || state.Consumers[1].CoverageGap != nil {
		t.Fatalf("github's gaps = %+v and %+v, want none open and stream restored 2–3 given up at %s with its note", state.Consumers[1].CoverageGap, got, resolved)
	}
	older, changed := withoutIntakeCoverageGaps(state)
	if !changed || older.Consumers[0].CoverageGap != nil || older.Consumers[1].GivenUpGap != nil ||
		state.Consumers[0].CoverageGap == nil || state.Consumers[1].GivenUpGap == nil {
		t.Fatalf("older shape = %+v, changed=%t; want both gaps removed without mutating the original", older.Consumers, changed)
	}
	if _, changed := withoutIntakeCoverageGaps(older); changed {
		t.Fatal("stripping already-absent gaps reported a change")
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
			if len(served.Consumers) != 2 {
				t.Fatalf("consumers = %+v, want two", served.Consumers)
			}
			gap, got := served.Consumers[0]["coverageGap"]
			if got != tc.want {
				t.Fatalf("coverageGap present = %t, want %t", got, tc.want)
			}
			var held struct {
				Held      string `json:"held"`
				LastError string `json:"lastError"`
			}
			if tc.want && (json.Unmarshal(gap, &held) != nil || held.Held != "log down" || !strings.Contains(held.LastError, "taken as down")) {
				t.Fatalf("coverageGap = %s, want it to name the held case and the repair's last error", gap)
			}
			if _, got := served.Consumers[1]["givenUpGap"]; got != tc.want {
				t.Fatalf("givenUpGap present = %t, want %t", got, tc.want)
			}
		})
	}
	if state.Consumers[0].CoverageGap == nil || state.Consumers[1].GivenUpGap == nil {
		t.Fatal("serving an older client mutated the original state")
	}
}

// A caller below the entry is served no `intakeGiveUps.repairs`, and the state it was cut from
// keeps the count; a caller at the entry is served it.
func TestRepairGiveUpCountsRespectTheCallerContract(t *testing.T) {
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
				IntakeGiveUps map[string]json.RawMessage `json:"intakeGiveUps"`
			}
			if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:4100", tc.contract), &served); err != nil {
				t.Fatal(err)
			}
			if _, got := served.IntakeGiveUps["repairs"]; got != tc.want {
				t.Fatalf("intakeGiveUps.repairs present = %t, want %t", got, tc.want)
			}
		})
	}
	if len(state.IntakeGiveUps.Repairs) != 1 {
		t.Fatal("serving an older client mutated the original state")
	}
	if _, changed := withoutIntakeRepairGiveUps(State{}); changed {
		t.Fatal("stripping absent repair counts reported a change")
	}
}
