package projection

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheIssueWhoseTreeRootTheRecordDoesNotHoldIsUnclassified(t *testing.T) {
	unrecorded := lineIssue("LEGION-301", "LEGION-300", "todo", phase.Admitted, "LEGION-301")
	gatedRoot := lineIssue("LEGION-310", "LEGION-310", "todo", phase.Admitted, "LEGION-310")
	gatedMember := lineIssue("LEGION-311", "LEGION-310", "todo", phase.Admitted, "LEGION-311")
	gatedMember.Parent = record.ParentOf("LEGION-310")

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
			name: "an unrecorded tree root with a gate row standing open",
			store: projectionStore{issues: []record.Issue{unrecorded},
				gates: map[string]map[record.DesignStep]record.DesignGate{
					"LEGION-300": openGate("LEGION-300", projectedAt.Add(-time.Hour))}},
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
		{
			name: "a recorded tree root under a shut gate",
			store: projectionStore{issues: []record.Issue{gatedRoot, gatedMember},
				slots:      []record.Slot{{Issue: "LEGION-310", Index: 0, AdmittedAt: projectedAt}},
				lifecycles: []string{"LEGION-310"},
				gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-310": shutGate("LEGION-310")}},
			issue: "LEGION-311",
			want:  api.HeldIssue{Issue: "LEGION-311", Reason: record.HeldDesignGate, HeldBy: []string{"LEGION-310"}},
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
