//go:build catchupload

package loadrun

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRolloutAccountingKeepsSecondsAfterOfferedArrivals(t *testing.T) {
	start := time.Now()
	report := Report{
		Parameters: Run{Duration: time.Second, Rollout: true, Offers: []Offer{{Kind: "session", PerSecond: 1, Contexts: 1}}},
		Started:    start, RolloutCompletedAt: start.Add(1500 * time.Millisecond), MeasuredUntil: start.Add(3 * time.Second),
		Seconds: []Second{
			{Index: 0, Kinds: map[string]Counts{"session": {}}},
			{Index: 1, Kinds: map[string]Counts{"session": {}}},
			{Index: 2, Kinds: map[string]Counts{"session": {}}},
		},
	}
	if err := report.CheckAccounting(); err != nil {
		t.Fatalf("actual rollout seconds were refused: %v", err)
	}
	report.Seconds = report.Seconds[:1]
	if err := report.CheckAccounting(); err == nil {
		t.Fatal("rollout accounting accepted clipping to the offered-arrival duration")
	}
}

func recordedRolloutOverlap(t *testing.T) (Replacement, []SlotChange) {
	t.Helper()
	at := func(value string) time.Time {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339Nano, "2026-12-27T"+value+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	event := Replacement{
		Old: 1, Successor: 13, Started: at("09:19:22.207422627"), Ready: at("09:19:26.116380698"),
		OverlapAttemptLimit: rolloutOverlapAttemptLimit,
	}
	start := at("09:19:48.297948780")
	changes := []SlotChange{{Replica: 0, At: start}}
	for id := 1; id <= 11; id++ {
		changes = append(changes, SlotChange{Replica: id, At: start, Held: 6})
	}
	changes = append(changes,
		SlotChange{Replica: 12, At: start, Held: 5},
		SlotChange{Replica: 13, At: start, Held: 1, Order: 1},
		SlotChange{Replica: 8, At: at("09:19:49.706936117"), Held: 5, Order: 6899},
		SlotChange{Replica: 9, At: at("09:19:49.783673647"), Held: 5, Order: 6941},
		SlotChange{Replica: 10, At: at("09:19:49.859525468"), Held: 5, Order: 6789},
		SlotChange{Replica: 11, At: at("09:19:49.934881819"), Held: 5, Order: 6895},
		SlotChange{Replica: 13, At: at("09:20:08.313349375"), Held: 2, Order: 216},
		SlotChange{Replica: 13, At: at("09:20:08.313862249"), Held: 3, Order: 217},
		SlotChange{Replica: 13, At: at("09:20:08.313874024"), Held: 4, Order: 218},
		SlotChange{Replica: 13, At: at("09:20:08.313904419"), Held: 5, Order: 219},
	)
	return event, changes
}

func TestRolloutRetriesRecordedSlotReleasesWithoutErasingAttempts(t *testing.T) {
	event, changes := recordedRolloutOverlap(t)
	start := changes[0].At
	end := time.Date(2026, time.December, 27, 9, 19, 50, 99321138, time.UTC)
	original := slices.Clone(changes)
	slices.Reverse(changes)
	for {
		accepted, err := event.recordOverlap(changes, 12, start, end)
		if err != nil {
			t.Fatal(err)
		}
		if accepted {
			break
		}
		start, end = end, end.Add(2*time.Second)
	}
	if len(event.OverlapAttempts) != 12 {
		t.Fatalf("recorded convergence used %d attempts, want 12", len(event.OverlapAttempts))
	}
	first := event.OverlapAttempts[0]
	want := []OverlapDeficit{
		{At: original[14].At, Holders: 13, Slots: 71, MissingSlots: 1},
		{At: original[15].At, Holders: 13, Slots: 70, MissingSlots: 2},
		{At: original[16].At, Holders: 13, Slots: 69, MissingSlots: 3},
		{At: original[17].At, Holders: 13, Slots: 68, MissingSlots: 4},
	}
	if !slices.Equal(first.Deficits, want) {
		t.Fatalf("first rejected overlap recorded %+v, want %+v", first.Deficits, want)
	}
	for index, attempt := range event.OverlapAttempts[:11] {
		if len(attempt.Deficits) == 0 {
			t.Fatalf("rejected attempt %d lost its deficient states", index+1)
		}
	}
	if last := event.OverlapAttempts[11]; len(last.Deficits) != 0 || last.Started != event.OverlapStarted || last.Ended != event.OverlapEnded {
		t.Fatalf("accepted overlap does not match the last attempt: %+v", event)
	}
	event.OldStopStarted = end
	event.OldStopped = end.Add(time.Millisecond)
	report := Report{Parameters: Run{Replicas: 12, RolloutSteps: 1}, Replacements: []Replacement{event}, SlotChanges: changes}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.CheckRollout(); err != nil {
		t.Fatalf("recorded rejected windows prevented a valid final overlap: %v", err)
	}
	if len(decoded.Replacements[0].OverlapAttempts) != 12 || !slices.Equal(decoded.Replacements[0].OverlapAttempts[0].Deficits, want) {
		t.Fatal("the report omitted rejected attempts or missing-slot states")
	}
	slices.Reverse(changes)
	if !slices.Equal(changes, original) {
		t.Fatal("overlap validation changed the producer's slot transitions")
	}
}

func TestRolloutPermanentSlotLossExhaustsCandidateBound(t *testing.T) {
	event, changes := recordedRolloutOverlap(t)
	changes = changes[:15]
	start := changes[0].At
	end := start.Add(2 * time.Second)
	for attempt := 1; attempt <= 24; attempt++ {
		accepted, err := event.recordOverlap(changes, 12, start, end)
		if accepted {
			t.Fatalf("attempt %d accepted a permanently missing slot", attempt)
		}
		if attempt < 24 && err != nil {
			t.Fatalf("attempt %d stopped before the bound: %v", attempt, err)
		}
		if attempt == 24 && err == nil {
			t.Fatal("the last deficient candidate did not fail at the bound")
		}
		start, end = end, end.Add(2*time.Second)
	}
	if len(event.OverlapAttempts) != 24 || !event.OverlapStarted.IsZero() || !event.OldStopStarted.IsZero() {
		t.Fatalf("exhausted overlap retained an accepted window or lost attempts: %+v", event)
	}
	for index, attempt := range event.OverlapAttempts {
		if len(attempt.Deficits) != 1 || attempt.Deficits[0].MissingSlots != 1 || attempt.Deficits[0].Holders != 13 {
			t.Fatalf("attempt %d omitted the permanently missing slot: %+v", index+1, attempt)
		}
	}
	if _, err := event.recordOverlap(changes, 12, start, end); err == nil || len(event.OverlapAttempts) != 24 {
		t.Fatal("the exhausted fixture admitted a twenty-fifth candidate")
	}
	report := Report{Parameters: Run{Replicas: 12, RolloutSteps: 1}, Replacements: []Replacement{event}, SlotChanges: changes}
	if err := report.CheckRollout(); err == nil {
		t.Fatal("rollout accepted an exhausted overlap")
	}
	last := event.OverlapAttempts[len(event.OverlapAttempts)-1]
	event.OverlapStarted, event.OverlapEnded = last.Started, last.Ended
	event.OldStopStarted, event.OldStopped = last.Ended, last.Ended.Add(time.Millisecond)
	report.Replacements[0] = event
	if err := report.CheckRollout(); err == nil || !strings.Contains(err.Error(), "no covered overlap") {
		t.Fatalf("rollout accepted a stopped predecessor after exhausted candidates: %v", err)
	}
}

func TestRolloutRejectsBrokenFinalOverlapAndMissingDeficits(t *testing.T) {
	for _, control := range []string{"broken-final-window", "erased-rejection", "short-window", "lost-holder", "missing-attempts", "over-limit"} {
		t.Run(control, func(t *testing.T) {
			event, changes := recordedRolloutOverlap(t)
			start := changes[0].At
			end := start.Add(2 * time.Second)
			if accepted, err := event.recordOverlap(changes, 12, start, end); err != nil || accepted {
				t.Fatalf("first broken overlap: accepted %v, error %v", accepted, err)
			}
			start = time.Date(2026, time.December, 27, 9, 20, 9, 0, time.UTC)
			end = start.Add(time.Second)
			if accepted, err := event.recordOverlap(changes, 12, start, end); err != nil || !accepted {
				t.Fatalf("settled overlap: accepted %v, error %v", accepted, err)
			}
			event.OldStopStarted, event.OldStopped = end, end.Add(time.Millisecond)
			switch control {
			case "broken-final-window":
				changes = append(changes, SlotChange{Replica: 8, At: start.Add(time.Millisecond), Held: 4, Order: 6900})
			case "erased-rejection":
				event.OverlapAttempts[0].Deficits = nil
			case "short-window":
				event.OverlapAttempts[1].Ended = start.Add(999 * time.Millisecond)
				event.OverlapEnded = event.OverlapAttempts[1].Ended
			case "lost-holder":
				changes = append(changes,
					SlotChange{Replica: 13, At: start.Add(time.Millisecond), Held: 0, Order: 220},
					SlotChange{Replica: 8, At: start.Add(time.Millisecond), Held: 10, Order: 6900},
				)
			case "missing-attempts":
				event.OverlapAttempts = nil
			case "over-limit":
				event.OverlapAttemptLimit++
			}
			report := Report{Parameters: Run{Replicas: 12, RolloutSteps: 1}, Replacements: []Replacement{event}, SlotChanges: changes}
			if err := report.CheckRollout(); err == nil {
				t.Fatalf("rollout accepted %s", control)
			}
		})
	}
}

func TestRolloutOverlapKeepsTransientLossAndExcludesItsClosingEdge(t *testing.T) {
	event, changes := recordedRolloutOverlap(t)
	start := time.Date(2026, time.December, 27, 9, 20, 9, 0, time.UTC)
	missing := start.Add(time.Millisecond)
	changes = append(changes,
		SlotChange{Replica: 8, At: missing, Held: 4, Order: 6900},
		SlotChange{Replica: 8, At: start.Add(2 * time.Millisecond), Held: 5, Order: 6901},
	)
	if accepted, err := event.recordOverlap(changes, 12, start, start.Add(time.Second)); err != nil || accepted {
		t.Fatalf("transient slot loss was accepted: %v, error %v", accepted, err)
	}
	want := []OverlapDeficit{{At: missing, Holders: 13, Slots: 71, MissingSlots: 1}}
	if !slices.Equal(event.OverlapAttempts[0].Deficits, want) {
		t.Fatalf("recovered slot loss was erased: %+v", event.OverlapAttempts[0])
	}
	start = start.Add(time.Second)
	end := start.Add(time.Second)
	changes = append(changes, SlotChange{Replica: 8, At: end, Held: 4, Order: 6902})
	if accepted, err := event.recordOverlap(changes, 12, start, end); err != nil || !accepted {
		t.Fatalf("loss at the closing edge invalidated the prior full second: %v, error %v", accepted, err)
	}
	next := Replacement{Old: event.Old, OverlapAttemptLimit: rolloutOverlapAttemptLimit}
	if accepted, err := next.recordOverlap(changes, 12, end, end.Add(time.Second)); err != nil || accepted {
		t.Fatalf("loss at the opening edge was accepted: %v, error %v", accepted, err)
	}
	holderOnly := Replacement{Old: event.Old, OverlapAttemptLimit: rolloutOverlapAttemptLimit}
	changes = append(changes,
		SlotChange{Replica: 13, At: end, Held: 0, Order: 220},
		SlotChange{Replica: 8, At: end, Held: 10, Order: 6903},
	)
	if accepted, err := holderOnly.recordOverlap(changes, 12, end, end.Add(time.Second)); err != nil || accepted {
		t.Fatalf("72 slots held by only twelve replicas were accepted: %v, error %v", accepted, err)
	}
	want = []OverlapDeficit{{At: end, Holders: 12, Slots: 72}}
	if !slices.Equal(holderOnly.OverlapAttempts[0].Deficits, want) {
		t.Fatalf("holder-only deficit recorded %+v, want %+v", holderOnly.OverlapAttempts[0].Deficits, want)
	}
}

func TestRolloutAdmissionStillRejectsReplicaCountFractions(t *testing.T) {
	start := time.Date(2026, time.December, 27, 9, 19, 48, 0, time.UTC)
	report := Report{Parameters: Run{Replicas: 12, Rollout: true}, Started: start, MeasuredUntil: start.Add(10 * time.Second), SlotsHeldAtStart: true}
	for id := range 13 {
		held := 6
		if id == 11 {
			held = 5
		} else if id == 12 {
			held = 1
		}
		report.SlotChanges = append(report.SlotChanges, SlotChange{Replica: id, At: start, Held: held})
	}
	for second := range 10 {
		tokens := map[int]map[string]uint64{}
		for id := range 13 {
			tokens[id] = map[string]uint64{"session": 54}
		}
		report.Seconds = append(report.Seconds, Second{
			Index: second, Kinds: map[string]Counts{"session": {Tokens: 702}, "daemon": {Tokens: 1}},
			ReplicaTokens: tokens,
		})
	}
	err := report.CheckAdmission(false, false)
	if err == nil || !strings.Contains(err.Error(), "above slot allowance") {
		t.Fatalf("replica-count admission did not violate its held-slot allowance: %v", err)
	}
	for index := range report.Seconds {
		report.Seconds[index].ReplicaTokens = map[int]map[string]uint64{}
		for id := range 13 {
			count := uint64(65)
			if id == 11 {
				count = 54
			} else if id == 12 {
				count = 10
			}
			report.Seconds[index].ReplicaTokens[id] = map[string]uint64{"session": count}
		}
		counts := report.Seconds[index].Kinds["session"]
		counts.Tokens = 779
		report.Seconds[index].Kinds["session"] = counts
	}
	if err := report.CheckAdmission(false, false); err != nil {
		t.Fatalf("held-slot admission control was refused: %v", err)
	}
}
