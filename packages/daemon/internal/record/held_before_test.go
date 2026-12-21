package record

import (
	"slices"
	"testing"
)

// The reason table gives holds that precede dispatch_blocker precedence over the links.
func TestHeldWordsBeforeDispatchBlocker(t *testing.T) {
	var before []HeldReason
	for _, word := range HeldReasons {
		if HeldBefore(word, HeldDispatchBlocker) {
			before = append(before, word)
		}
	}
	want := []HeldReason{HeldTreeClosed, HeldTreeParked, HeldLabelOff, HeldAncestry, HeldRootAwaitingPerson, HeldAwaitingChildren}
	if !slices.Equal(before, want) {
		t.Errorf("the words HeldBefore reads before dispatch_blocker = %v, want %v", before, want)
	}
	for _, word := range []HeldReason{HeldDispatchBlocker, HeldChildrenFirst, HeldAcceptedAncestor, HeldChildrenBeforeRetro,
		HeldTaskStopped, HeldAtWork, HeldUnclassified, "", "not_a_word"} {
		if HeldBefore(word, HeldDispatchBlocker) {
			t.Errorf("HeldBefore(%q, dispatch_blocker) = true, want false", word)
		}
	}
	if HeldBefore(HeldTreeClosed, "not_a_word") {
		t.Errorf("HeldBefore(tree_closed, an unknown word) = true, want false: an unknown word ranks nowhere")
	}
}
