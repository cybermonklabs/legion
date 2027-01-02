package supervise

import "testing"

func TestTheTurnLogEndLineNamesNoDeliveryForATurnThatIsNoTasks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	wantTurnLine(t, h, startedLine, h.generation(), "")

	h.must(StreamTurnEnd{Claim: testToken})
	wantTurnLine(t, h, endedLine, h.generation(), "")
}

func TestTheTurnLogEndLineNamesWhatItsOwnStartLineNamed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: testToken})

	starts, ends := h.records.of(startedLine), h.records.of(endedLine)
	if len(starts) != 2 || len(ends) != 2 {
		t.Fatalf("the log holds %d starts and %d ends, want two of each", len(starts), len(ends))
	}
	for i := range starts {
		start, started := starts[i].attr("delivery")
		end, ended := ends[i].attr("delivery")
		if started != ended || (started && start.String() != end.String()) {
			t.Fatalf("turn %d started naming delivery %v (present %v) and ended naming %v (present %v)",
				i+1, start, started, end, ended)
		}
	}
	if start, ok := starts[0].attr("delivery"); !ok {
		t.Fatalf("the task's own turn started naming %v (present %v), want", start, ok)
	}
}
