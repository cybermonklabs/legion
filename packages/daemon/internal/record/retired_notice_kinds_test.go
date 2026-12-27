package record

import (
	"slices"
	"testing"
)

// The sender keeps a retired row's words in its log only where the row was their only copy, so the
// kinds it keeps are a part of the kinds it retires. A release that adds a kind to the second list
// alone would log words that still reach their reader somewhere else.
func TestTheKindsWhoseWordsTheSenderKeepsAreRetiredKinds(t *testing.T) {
	t.Parallel()
	kinds := make([]NoticeKind, 0, len(controllerNoticeClasses))
	for kind := range controllerNoticeClasses {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	var retired, kept []NoticeKind
	for _, kind := range kinds {
		if kind == TreeStalledNotice {
			if RetiredControllerNoticeKind(kind) || RetiredNoticeHasNoOtherReader(kind) {
				t.Errorf("quiet-tree notice %q must stay deliverable", kind)
			}
			continue
		}
		if !RetiredControllerNoticeKind(kind) {
			t.Errorf("classified controller notice kind %q is not retired", kind)
		} else {
			retired = append(retired, kind)
		}
		if !RetiredNoticeHasNoOtherReader(kind) {
			continue
		}
		kept = append(kept, kind)
	}
	if len(kinds) == 0 || len(retired) == 0 {
		t.Fatalf("this release retires %d of the %d kinds of the controller notice table; with none, this test reads an empty set and shows nothing", len(retired), len(kinds))
	}
	if len(kept) == 0 {
		t.Errorf("this release retires %v and keeps the words of none; a kind whose row was the only copy of its words belongs in the second list", retired)
	}
}
