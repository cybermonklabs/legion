package delivery

import (
	"testing"
	"time"
)

func TestATurnThePassAllowanceCutsIsNotRecorded(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	var holder int64
	for i := range 3 {
		holder = rig.deployed(t, "acme/widgets", "renderer", commitNumbered(i+1), merged.Add(time.Duration(i+1)*time.Hour))
	}
	for number := 1; number <= 100; number++ {
		rig.merged(t, "acme/widgets", number, commitNumbered(1000+number), merged.Add(time.Duration(number)*time.Second))
		rig.compares.answer(commitNumbered(1), commitNumbered(1000+number), answerAhead)
		rig.compares.answer(commitNumbered(2), commitNumbered(1000+number), answerDiverged)
		rig.compares.answer(commitNumbered(3), commitNumbered(1000+number), answerBehind)
	}

	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 33); got != holder {
		t.Fatalf("after the first pass acme/widgets#33 is deployed by %d, want %d: 33 turns of three calls fit the allowance", got, holder)
	}
	if got := rig.deployOf(t, "acme/widgets", 34); got != 0 {
		t.Fatalf("after the first pass acme/widgets#34 is deployed by %d, want none: the allowance ran out in its turn", got)
	}
	if ended := turnsEnded(t, rig); len(ended) != 0 {
		t.Fatalf("after the first pass the turns of acme/widgets recorded are %v, want none: #34's turn ended when the pass's allowance ran out, which says nothing of the pull request", ended)
	}

	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 34); got != holder {
		t.Errorf("after the second pass acme/widgets#34 is deployed by %d, want %d: the turn the first pass's allowance cut is taken first in the next pass", got, holder)
	}
}
