package phase

import (
	"slices"
	"testing"
)

func TestPhaseValuesMatchWorkflowWireContract(t *testing.T) {
	want := []string{
		"admitted", "awaiting_person", "awaiting_children", "planning", "implementing", "testing", "reviewing",
		"step", "accepting", "retro", "merging", "verifying", "done", "held",
	}
	got := make([]string, len(All))
	for index, value := range All {
		got[index] = string(value)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("All = %q, want %q", got, want)
	}
}

func TestBackwardPairsHoldsEveryMoveBack(t *testing.T) {
	pairs := BackwardPairs()
	if len(pairs) != 21 {
		t.Fatalf("BackwardPairs has %d pairs, want 21: %q", len(pairs), pairs)
	}
	seen := map[string]bool{}
	for _, pair := range pairs {
		if seen[pair] {
			t.Fatalf("BackwardPairs repeats %q", pair)
		}
		seen[pair] = true
		from, to, ok := ParsePair(pair)
		if !ok {
			t.Fatalf("ParsePair(%q) refused a pair of its own list", pair)
		}
		if !MovesBack(from, to) {
			t.Fatalf("%q is no move back", pair)
		}
	}
	for _, want := range []string{"implementing-planning", "merging-retro", "merging-implementing"} {
		if !seen[want] {
			t.Fatalf("BackwardPairs misses %q: %q", want, pairs)
		}
	}
	pairs[0] = "rubbish"
	if BackwardPairs()[0] == "rubbish" {
		t.Fatal("BackwardPairs returned the stored slice, which a caller can overwrite")
	}
}

func TestParsePairReadsOnlyKnownMovesBack(t *testing.T) {
	for _, testCase := range []struct {
		name string
		text string
		from Phase
		to   Phase
		ok   bool
	}{
		{name: "a move back", text: "reviewing-implementing", from: Reviewing, to: Implementing, ok: true},
		{name: "the phase word holding an underscore", text: "awaiting_person-planning"},
		{name: "a forward pair of Order, which MovePairs holds", text: "retro-merging", from: Retro, to: Merging, ok: true},
		{name: "another forward pair of Order", text: "planning-implementing", from: Planning, to: Implementing, ok: true},
		{name: "a step returning to itself", text: "testing-testing", from: Testing, to: Testing, ok: true},
		{name: "a phase whose step never returns to itself", text: "planning-planning"},
		{name: "a phase that is no part of the line", text: "held-planning"},
		{name: "rubbish", text: "not a pair at all"},
		{name: "nothing", text: ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			from, to, ok := ParsePair(testCase.text)
			if ok != testCase.ok || from != testCase.from || to != testCase.to {
				t.Fatalf("ParsePair(%q) = %q, %q, %t, want %q, %q, %t",
					testCase.text, from, to, ok, testCase.from, testCase.to, testCase.ok)
			}
		})
	}
}

func TestMovesBackIgnoresPhasesOutsideOrder(t *testing.T) {
	if !MovesBack(Retro, Testing) {
		t.Fatal("retro -> testing is a move back")
	}
	if MovesBack(Testing, Retro) {
		t.Fatal("testing -> retro moves forward")
	}
	for _, outside := range []Phase{Admitted, AwaitingPerson, AwaitingChildren, Step, Verifying, Done, Held} {
		if MovesBack(Merging, outside) || MovesBack(outside, Planning) {
			t.Fatalf("%s stands outside Order, so MovesBack answers no move into or out of it", outside)
		}
	}
}

func TestTheStepPhaseEndsWithNoHandoffRecord(t *testing.T) {
	if word, writer, ok := Handoff(Step); ok {
		t.Errorf("Handoff(step) = %q, %q, true; want no handoff record", word, writer)
	}
}

func TestMovePairsTakeTheStepPairs(t *testing.T) {
	pairs := MovePairs()
	if len(pairs) != 60 {
		t.Fatalf("MovePairs has %d pairs, want 60: %q", len(pairs), pairs)
	}
	if !slices.Equal(pairs[:21], BackwardPairs()) {
		t.Fatalf("MovePairs begins %q, want BackwardPairs %q in their order", pairs[:21], BackwardPairs())
	}
	forward := []string{
		"planning-implementing", "planning-testing", "planning-reviewing", "planning-accepting", "planning-retro", "planning-merging",
		"implementing-testing", "implementing-reviewing", "implementing-accepting", "implementing-retro", "implementing-merging",
		"testing-reviewing", "testing-accepting", "testing-retro", "testing-merging",
		"reviewing-accepting", "reviewing-retro", "reviewing-merging",
		"accepting-retro", "accepting-merging",
		"retro-merging",
	}
	if !slices.Equal(pairs[21:42], forward) {
		t.Fatalf("MovePairs goes on %q, want the forward pairs %q", pairs[21:42], forward)
	}
	var step []string
	for _, to := range []string{"planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging"} {
		step = append(step, "step-"+to)
	}
	for _, from := range []string{"planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging"} {
		step = append(step, from+"-step")
	}
	step = append(step, "step-step")
	if !slices.Equal(pairs[42:57], step) {
		t.Fatalf("MovePairs goes on %q, want the pairs of step %q", pairs[42:57], step)
	}
	if same := []string{"implementing-implementing", "testing-testing", "reviewing-reviewing"}; !slices.Equal(pairs[57:], same) {
		t.Fatalf("MovePairs ends %q, want the same-step returns %q", pairs[57:], same)
	}
	for _, tc := range []struct {
		from, to Phase
		want     bool
	}{
		{Step, Implementing, true}, {Implementing, Step, true}, {Step, Step, true}, {Step, Merging, true}, {Planning, Step, true},
		{Testing, Reviewing, true}, {Reviewing, Testing, true}, {Implementing, Planning, true}, {Retro, Merging, true},
		{Testing, Testing, true}, {Reviewing, Reviewing, true}, {Implementing, Implementing, true},
		{Planning, Planning, false}, {Accepting, Accepting, false}, {Retro, Retro, false}, {Merging, Merging, false},
		{Held, Planning, false}, {Merging, Done, false}, {Admitted, Planning, false},
		{Step, Held, false}, {Done, Step, false}, {Held, Held, false},
	} {
		if got := IsMovePair(tc.from, tc.to); got != tc.want {
			t.Fatalf("IsMovePair(%s, %s) = %t, want %t", tc.from, tc.to, got, tc.want)
		}
	}
	if from, to, ok := ParsePair("step-step"); !ok || from != Step || to != Step {
		t.Fatalf("ParsePair(step-step) = %q, %q, %t, want step, step, true", from, to, ok)
	}
	pairs[0] = "rubbish"
	if MovePairs()[0] == "rubbish" {
		t.Fatal("MovePairs returned the stored slice, which a caller can overwrite")
	}
}
