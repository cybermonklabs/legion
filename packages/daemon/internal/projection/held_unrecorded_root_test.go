package projection

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheIssueWhoseTreeRootTheRecordDoesNotHoldIsUnclassified(t *testing.T) {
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
