package record

import (
	"slices"
	"testing"
)

func TestTheHeldWordsThatTakeTheBlockedArmAreTheEightTheLadderReadsBeforeTheLinks(t *testing.T) {
	t.Parallel()
	var before []HeldReason
	for _, word := range HeldReasons {
		if HeldBefore(word, HeldDispatchBlocker) {
			before = append(before, word)
		}
	}
	want := []HeldReason{HeldRootMergeRead, HeldTreeClosed, HeldTreeParked, HeldLabelOff, HeldAncestry, HeldRootAwaitingPerson,
		HeldAwaitingChildren, HeldDesignGate}
	if !slices.Equal(before, want) {
		t.Errorf("the words HeldBefore reads before dispatch_blocker = %v, want %v", before, want)
	}
	for _, word := range []HeldReason{HeldDispatchBlocker, HeldChildrenFirst, HeldChildrenBeforeRetro,
		HeldTaskStopped, HeldAtWork, HeldUnclassified, "", "not_a_word"} {
		if HeldBefore(word, HeldDispatchBlocker) {
			t.Errorf("HeldBefore(%q, dispatch_blocker) = true, want false", word)
		}
	}
	if HeldBefore(HeldTreeClosed, "not_a_word") {
		t.Errorf("HeldBefore(tree_closed, an unknown word) = true, want false: an unknown word ranks nowhere")
	}
}
