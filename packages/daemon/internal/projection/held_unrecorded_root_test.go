package projection

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The absent root cannot account for a hold. Facts of the member still can.
func TestTheIssueWhoseTreeRootTheRecordDoesNotHoldIsUnclassified(t *testing.T) {
	// Each issue names no Dispatch parent: the parent chain is read from the store
	// (record.ReadParents), and these rows are about the tree root alone.
	unrecorded := lineIssue("LEGION-301", "LEGION-300", "todo", phase.Admitted, "LEGION-301")

	for _, tc := range []struct {
		name  string
		store projectionStore
		issue string
		want  api.HeldIssue
	}{
		{
			name:  "an unrecorded tree root and nothing else true of the issue",
			store: projectionStore{issues: []record.Issue{unrecorded}},
			issue: "LEGION-301",
			want:  api.HeldIssue{Issue: "LEGION-301", Reason: record.HeldUnclassified},
		},
		{
			// The gate is a row of its own, so the word must not turn on whether one was
			// written for a tree whose root the record does not hold.
			name: "an unrecorded tree root with a gate row standing open",
			store: projectionStore{issues: []record.Issue{unrecorded},
				gates: map[string]map[record.DesignStep]record.DesignGate{
					"LEGION-300": openGate("LEGION-300", projectedAt.Add(-time.Hour))}},
			issue: "LEGION-301",
			want:  api.HeldIssue{Issue: "LEGION-301", Reason: record.HeldUnclassified},
		},
		{
			// The ladder's order is not jumped: a word above `unclassified` that is true of
			// the issue itself is still the word, whatever the record holds of its tree root.
			name: "an unrecorded tree root and an unfinished Dispatch link",
			store: projectionStore{issues: []record.Issue{unrecorded},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-301", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				}},
			issue: "LEGION-301",
			want:  api.HeldIssue{Issue: "LEGION-301", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := wordFor(t, tc.store, tc.issue)
			if got.Reason != tc.want.Reason || !equalKeys(got.HeldBy, tc.want.HeldBy) {
				t.Fatalf("the held row of %s = %#v, want %#v", tc.issue, got, tc.want)
			}
		})
	}
}

// equalKeys is whether two lists of issue keys are the same list, an empty one and a nil one
// counting as one: the row's own wire form is what says whether `heldBy` is carried, and that is
// read by the test of C1's shapes rather than here.
func equalKeys(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
